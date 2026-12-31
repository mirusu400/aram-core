package interpreter

// AArch64 machine-code emitter for the native Thumb JIT (Android/arm64 host).
//
// This file has no build constraint on purpose: it is pure Go that only appends
// instruction words to a byte slice, so it compiles and its encodings are
// unit-tested on the amd64 development host (native_emit_arm64_test.go) even
// though the code only *executes* on arm64. Every instruction word here was
// checked against a real assembler (clang --target=aarch64). The parts that
// cannot be exercised off-device ??calling the emitted block, executable memory,
// and i-cache maintenance ??are in the build-tagged native_android_arm64.go and
// its assembly, and are documented there as requiring on-device validation.
//
// Register convention in an emitted block (a leaf AAPCS64 function; X0 = &regs[0]
// on entry, status in W0 on return):
//
//	X9        = ctx base (&regs[0]); set once by prologue
//	X13       = &interruptLines in whole-system blocks
//	W0        = working value / result (N,Z read from it in the flag helpers)
//	W1, W2    = scratch (flag/CPSR assembly)
//	W3        = shift carry (0/1) passed to commitNZC
//	W4, W5    = further scratch (register-specified shifts, carry-in ALU ops)
//
// Guest register i is at [X9, #4*i] (LDR/STR word offset i); regs[16] is CPSR
// with eager N(31)/Z(30)/C(29)/V(28) plus the T bit. AArch64 PSTATE.NZCV has the
// same semantics as ARM32 CPSR flags (including C = !borrow for subtract), so
// arithmetic flags come straight from the host via MRS NZCV with no fix-ups;
// logic/shift flags are assembled by hand to preserve C/V exactly as the
// interpreter does.

import "github.com/mirusu400/aram-core/cpu"

const (
	a64Base = 9  // X9 holds &regs[0]
	a64WZR  = 31 // the zero register
)

// AND-immediate templates (opcode | encoded bitmask, minus Rn/Rd), captured from
// clang: `and wd, wn, #mask`. Reused by ORing in (Rn<<5)|Rd.
const (
	a64MaskClearNZ   = 0x12007400 // & 0x3FFFFFFF (clear N,Z)
	a64MaskClearNZC  = 0x12007000 // & 0x1FFFFFFF (clear N,Z,C)
	a64MaskClearNZCV = 0x12006C00 // & 0x0FFFFFFF (clear N,Z,C,V)
	a64MaskN         = 0x12010000 // & 0x80000000 (isolate N)
	a64MaskTop4      = 0x12040C00 // & 0xF0000000 (isolate N,Z,C,V nibble)
	a64Mask1         = 0x12000000 // & 0x00000001 (isolate bit 0)
	a64MaskByte      = 0x12001C00 // & 0x000000FF (ARM register-shift count)
	a64MaskPageOff   = 0x12002400 // & 0x000003FF (1 KiB in-page offset)
	a64MaskTLBSet    = 0x12003000 // & 0x00001FFF (8192 two-way sets)
)

const (
	_ = uint(nativeTLBSetMask - 0x1fff)
	_ = uint(0x1fff - nativeTLBSetMask)
)

// Condition codes used by the emitted control flow.
const (
	a64CondEQ = 0 // equal
	a64CondNE = 1 // not equal
	a64CondHI = 8 // unsigned higher
)

type arm64emitter struct {
	buf            []byte
	tlb            uintptr // host address of the backend's software TLB (native_tlb.go)
	interruptLines uintptr // address of Backend.interruptLines for system polls
	activeCount    uintptr // address of Backend.nativeActiveCount
	bailAddress    uintptr // address of Backend.nativeBailAddress
	deadFlags      bool    // see commitFlags
}

func (e *arm64emitter) commitFlags(commit bool) { e.deadFlags = !commit }

var _ emitter = (*arm64emitter)(nil)

func (e *arm64emitter) w(word uint32) {
	e.buf = append(e.buf, byte(word), byte(word>>8), byte(word>>16), byte(word>>24))
}

func (e *arm64emitter) code() []byte { return e.buf }

// --- primitive encoders (all validated against clang) ----------------------

func (e *arm64emitter) ldrW(rt, gi uint32) { e.w(0xB9400000 | (gi << 10) | (a64Base << 5) | rt) } // ldr wt,[x9,#4*gi]
func (e *arm64emitter) strW(rt, gi uint32) { e.w(0xB9000000 | (gi << 10) | (a64Base << 5) | rt) } // str wt,[x9,#4*gi]

func (e *arm64emitter) movz(rd, imm16 uint32)   { e.w(0x52800000 | (imm16 << 5) | rd) } // movz wd,#imm16
func (e *arm64emitter) movk16(rd, imm16 uint32) { e.w(0x72A00000 | (imm16 << 5) | rd) } // movk wd,#imm16,lsl#16

// loadConst materialises a full 32-bit constant into wd (1 or 2 instructions).
func (e *arm64emitter) loadConst(rd, v uint32) {
	e.movz(rd, v&0xffff)
	if (v>>16)&0xffff != 0 {
		e.movk16(rd, (v>>16)&0xffff)
	}
}

// loadConst64 materialises a full 64-bit constant into xd (MOVZ plus one MOVK
// per non-zero 16-bit chunk). Used for the software-TLB base address.
func (e *arm64emitter) loadConst64(rd uint32, v uint64) {
	e.w(0xD2800000 | (uint32(v&0xffff) << 5) | rd) // movz xd,#imm16
	for hw := uint32(1); hw < 4; hw++ {
		chunk := uint32((v >> (16 * hw)) & 0xffff)
		if chunk != 0 {
			e.w(0xF2800000 | (hw << 21) | (chunk << 5) | rd) // movk xd,#imm16,lsl#(16*hw)
		}
	}
}

func (e *arm64emitter) addReg(rd, rn, rm uint32) { e.w(0x0B000000 | (rm << 16) | (rn << 5) | rd) } // add wd,wn,wm

// addLSL64 emits add xd, xn, xm, lsl #shift (64-bit, for TLB entry addressing).
func (e *arm64emitter) addLSL64(rd, rn, rm, shift uint32) {
	e.w(0x8B000000 | (rm << 16) | (shift << 10) | (rn << 5) | rd)
}

// addImm12X emits add xd, xn, #imm (64-bit).
func (e *arm64emitter) addImm12X(rd, rn, imm uint32) {
	e.w(0x91000000 | (imm << 10) | (rn << 5) | rd)
}

// ldrWoff/ldrXoff load a word / doubleword at a byte offset from a base
// register (scaled unsigned-offset form).
func (e *arm64emitter) ldrWoff(rt, rn, off uint32) {
	e.w(0xB9400000 | ((off / 4) << 10) | (rn << 5) | rt)
}

func (e *arm64emitter) ldarW(rt, rn uint32) {
	e.w(0x88DFFC00 | (rn << 5) | rt)
}
func (e *arm64emitter) ldarX(rt, rn uint32) {
	e.w(0xC8DFFC00 | (rn << 5) | rt)
}
func (e *arm64emitter) ldrXoff(rt, rn, off uint32) {
	e.w(0xF9400000 | ((off / 8) << 10) | (rn << 5) | rt)
}
func (e *arm64emitter) strWoff(rt, rn, off uint32) {
	e.w(0xB9000000 | ((off / 4) << 10) | (rn << 5) | rt)
}

func (e *arm64emitter) addImm12(rd, rn, imm uint32)  { e.w(0x11000000 | (imm << 10) | (rn << 5) | rd) } // add  wd,wn,#imm
func (e *arm64emitter) subImm12(rd, rn, imm uint32)  { e.w(0x51000000 | (imm << 10) | (rn << 5) | rd) } // sub  wd,wn,#imm
func (e *arm64emitter) addsImm12(rd, rn, imm uint32) { e.w(0x31000000 | (imm << 10) | (rn << 5) | rd) } // adds wd,wn,#imm
func (e *arm64emitter) subsImm12(rd, rn, imm uint32) { e.w(0x71000000 | (imm << 10) | (rn << 5) | rd) } // subs wd,wn,#imm

func (e *arm64emitter) addsReg(rd, rn, rm uint32) { e.w(0x2B000000 | (rm << 16) | (rn << 5) | rd) } // adds wd,wn,wm
func (e *arm64emitter) subsReg(rd, rn, rm uint32) { e.w(0x6B000000 | (rm << 16) | (rn << 5) | rd) } // subs wd,wn,wm
func (e *arm64emitter) adcsReg(rd, rn, rm uint32) { e.w(0x3A000000 | (rm << 16) | (rn << 5) | rd) } // adcs wd,wn,wm
func (e *arm64emitter) sbcsReg(rd, rn, rm uint32) { e.w(0x7A000000 | (rm << 16) | (rn << 5) | rd) } // sbcs wd,wn,wm
func (e *arm64emitter) andReg(rd, rn, rm uint32)  { e.w(0x0A000000 | (rm << 16) | (rn << 5) | rd) } // and  wd,wn,wm
func (e *arm64emitter) orrReg(rd, rn, rm uint32)  { e.w(0x2A000000 | (rm << 16) | (rn << 5) | rd) } // orr  wd,wn,wm
func (e *arm64emitter) eorReg(rd, rn, rm uint32)  { e.w(0x4A000000 | (rm << 16) | (rn << 5) | rd) } // eor  wd,wn,wm
func (e *arm64emitter) bicReg(rd, rn, rm uint32)  { e.w(0x0A200000 | (rm << 16) | (rn << 5) | rd) } // bic  wd,wn,wm
func (e *arm64emitter) mvn(rd, rm uint32)         { e.w(0x2A2003E0 | (rm << 16) | rd) }             // mvn  wd,wm
func (e *arm64emitter) mul(rd, rn, rm uint32)     { e.w(0x1B007C00 | (rm << 16) | (rn << 5) | rd) } // mul  wd,wn,wm

func (e *arm64emitter) lslI(rd, rn, sh uint32) { // lsl wd,wn,#sh (1..31)
	immr := (32 - sh) & 31
	imms := 31 - sh
	e.w(0x53000000 | (immr << 16) | (imms << 10) | (rn << 5) | rd)
}
func (e *arm64emitter) lsrI(rd, rn, sh uint32) {
	e.w(0x53000000 | (sh << 16) | (31 << 10) | (rn << 5) | rd)
} // lsr wd,wn,#sh
func (e *arm64emitter) asrI(rd, rn, sh uint32) {
	e.w(0x13000000 | (sh << 16) | (31 << 10) | (rn << 5) | rd)
} // asr wd,wn,#sh
func (e *arm64emitter) rorI(rd, rn, sh uint32) {
	e.w(0x13800000 | (rn << 16) | (sh << 10) | (rn << 5) | rd)
} // ror wd,wn,#sh (EXTR alias)
func (e *arm64emitter) lslV(rd, rn, rm uint32) {
	e.w(0x1AC02000 | (rm << 16) | (rn << 5) | rd)
}
func (e *arm64emitter) lsrV(rd, rn, rm uint32) {
	e.w(0x1AC02400 | (rm << 16) | (rn << 5) | rd)
}
func (e *arm64emitter) asrV(rd, rn, rm uint32) {
	e.w(0x1AC02800 | (rm << 16) | (rn << 5) | rd)
}
func (e *arm64emitter) rorV(rd, rn, rm uint32) {
	e.w(0x1AC02C00 | (rm << 16) | (rn << 5) | rd)
}

// 64-bit forms for the register-count shifts, whose carry-out is a fixed bit
// of the wide result (see shiftRegister). Words from Go's assembler.
func (e *arm64emitter) lslVX(rd, rn, rm uint32) { e.w(0x9AC02000 | (rm << 16) | (rn << 5) | rd) } // lslv xd,xn,xm
func (e *arm64emitter) lsrVX(rd, rn, rm uint32) { e.w(0x9AC02400 | (rm << 16) | (rn << 5) | rd) } // lsrv xd,xn,xm
func (e *arm64emitter) asrVX(rd, rn, rm uint32) { e.w(0x9AC02800 | (rm << 16) | (rn << 5) | rd) } // asrv xd,xn,xm
func (e *arm64emitter) lslX32(rd, rn uint32)    { e.w(0xD3607C00 | (rn << 5) | rd) }              // lsl xd,xn,#32
func (e *arm64emitter) lsrX32(rd, rn uint32)    { e.w(0xD360FC00 | (rn << 5) | rd) }              // lsr xd,xn,#32
func (e *arm64emitter) sxtw(rd, rn uint32)      { e.w(0x93407C00 | (rn << 5) | rd) }              // sxtw xd,wn

func (e *arm64emitter) csetEQ(rd uint32) { e.w(0x1A9F17E0 | rd) } // cset wd,eq
func (e *arm64emitter) csel(rd, rn, rm uint32, c uint8) {
	e.w(0x1A800000 | (rm << 16) | (uint32(c) << 12) | (rn << 5) | rd)
}                                                       // csel wd,wn,wm,cond
func (e *arm64emitter) cmp0(rn uint32)                  { e.w(0x71000000 | (rn << 5) | a64WZR) } // subs wzr,wn,#0
func (e *arm64emitter) mrsNZCV(rt uint32)               { e.w(0xD53B4200 | rt) }                 // mrs xt,nzcv
func (e *arm64emitter) msrNZCV(rt uint32)               { e.w(0xD51B4200 | rt) }                 // msr nzcv,xt
func (e *arm64emitter) andMask(rd, rn, template uint32) { e.w(template | (rn << 5) | rd) }       // and wd,wn,#mask
func (e *arm64emitter) ret()                            { e.w(0xD65F03C0) }                      // ret
func (e *arm64emitter) br(rn uint32)                    { e.w(0xD61F0000 | (rn << 5)) }          // br xn

// --- flag commit helpers (mirror the interpreter's flag semantics) ---------

// commitNZ sets N,Z from W0; preserves C,V.
func (e *arm64emitter) commitNZ() {
	if e.deadFlags {
		return
	}
	e.ldrW(1, cpu.RegisterCPSR)
	e.andMask(1, 1, a64MaskClearNZ)
	e.andMask(2, 0, a64MaskN) // W2 = W0 & 0x80000000 (N)
	e.orrReg(1, 1, 2)
	e.cmp0(0)
	e.csetEQ(2) // W2 = (W0 == 0)
	e.lslI(2, 2, 30)
	e.orrReg(1, 1, 2)
	e.strW(1, cpu.RegisterCPSR)
}

// commitNZC sets N,Z from W0 and C from W3 (0/1); preserves V.
func (e *arm64emitter) commitNZC() {
	if e.deadFlags {
		return
	}
	e.ldrW(1, cpu.RegisterCPSR)
	e.andMask(1, 1, a64MaskClearNZC)
	e.andMask(2, 0, a64MaskN)
	e.orrReg(1, 1, 2)
	e.cmp0(0)
	e.csetEQ(2)
	e.lslI(2, 2, 30)
	e.orrReg(1, 1, 2)
	e.lslI(2, 3, 29) // C from W3
	e.orrReg(1, 1, 2)
	e.strW(1, cpu.RegisterCPSR)
}

// commitNZCV sets N,Z,C,V from the host PSTATE (which matches ARM32 exactly).
// Must be emitted immediately after the defining ADDS/SUBS (MRS reads the flags
// before anything clobbers them).
func (e *arm64emitter) commitNZCV(bool) {
	if e.deadFlags {
		return
	}
	e.mrsNZCV(1) // X1[31:28] = NZCV
	e.ldrW(2, cpu.RegisterCPSR)
	e.andMask(2, 2, a64MaskClearNZCV)
	e.andMask(1, 1, a64MaskTop4)
	e.orrReg(2, 2, 1)
	e.strW(2, cpu.RegisterCPSR)
}

// --- emitter interface: one Thumb instruction each -------------------------

// prologue puts the argument pointers in base registers: X9 = &regs[0] (X0),
// X10 = &nativeRemain (X1). Both are caller-saved temporaries; the leaf block
// keeps them without saving.
func (e *arm64emitter) prologue() {
	e.w(0xAA0003E9) // mov x9, x0   (&regs[0])
	e.w(0xAA0103EA) // mov x10, x1  (&nativeRemain)
	if e.tlb != 0 {
		// X11 and X12 hold the software TLB's read and write half-tables for
		// the whole block. The self-loop back-edge targets the gate, which is
		// emitted after this prologue, so they stay live across loop iterations
		// and a memory op costs no constant materialisation. The write half
		// gets its own register rather than an offset from X11 because the
		// table is far larger than a scaled unsigned-offset immediate reaches.
		e.loadConst64(11, uint64(e.tlb))
		e.loadConst64(12, uint64(e.tlb)+tlbWriteOffset)
	}
	if e.interruptLines != 0 {
		// X13 is caller-saved and otherwise unused by body emitters. Keeping the
		// line address here removes four constant-materialisation instructions
		// from every guest instruction's system poll.
		e.loadConst64(13, uint64(e.interruptLines))
	}
	if e.activeCount != 0 {
		e.loadConst64(14, uint64(e.activeCount))
	}
}

func (e *arm64emitter) mark() int           { return len(e.buf) }
func (e *arm64emitter) appendCode(c []byte) { e.buf = append(e.buf, c...) }

func (e *arm64emitter) ldrRemain(rt uint32) { e.w(0xB9400140 | rt) } // ldr wt,[x10]
func (e *arm64emitter) strRemain(rt uint32) { e.w(0xB9000140 | rt) } // str wt,[x10]

// bUncond emits B to a byte displacement relative to the current instruction.
func (e *arm64emitter) bUncond(rel int) { e.w(0x14000000 | (uint32(rel/4) & 0x3FFFFFF)) }

// bCond emits B.<cond> to a byte displacement relative to the current instruction.
func (e *arm64emitter) bCond(cond uint8, rel int) {
	e.w(0x54000000 | ((uint32(rel/4) & 0x7FFFF) << 5) | uint32(cond))
}

// patchB rewrites the unconditional B word at byte offset pos to branch to target.
func (e *arm64emitter) patchB(pos, target int) {
	word := uint32(0x14000000) | (uint32((target-pos)/4) & 0x3FFFFFF)
	e.buf[pos] = byte(word)
	e.buf[pos+1] = byte(word >> 8)
	e.buf[pos+2] = byte(word >> 16)
	e.buf[pos+3] = byte(word >> 24)
}

// patchBCond rewrites the B.cond word at byte offset pos to branch to target.
func (e *arm64emitter) patchBCond(pos, target int, cond uint8) {
	word := uint32(0x54000000) | ((uint32((target-pos)/4) & 0x7FFFF) << 5) | uint32(cond)
	e.buf[pos] = byte(word)
	e.buf[pos+1] = byte(word >> 8)
	e.buf[pos+2] = byte(word >> 16)
	e.buf[pos+3] = byte(word >> 24)
}

// patchCBZ rewrites the placeholder at pos as CBZ Wrt,target. The interrupt
// poll uses it to skip every CPSR access while no line is asserted.
func (e *arm64emitter) patchCBZ(pos, target int, rt uint32) {
	word := uint32(0x34000000) | (uint32((target-pos)/4)&0x7ffff)<<5 | rt
	e.buf[pos] = byte(word)
	e.buf[pos+1] = byte(word >> 8)
	e.buf[pos+2] = byte(word >> 16)
	e.buf[pos+3] = byte(word >> 24)
}

func (e *arm64emitter) patchCBZX(pos, target int, rt uint32) {
	word := uint32(0xB4000000) | (uint32((target-pos)/4)&0x7ffff)<<5 | rt
	e.buf[pos] = byte(word)
	e.buf[pos+1] = byte(word >> 8)
	e.buf[pos+2] = byte(word >> 16)
	e.buf[pos+3] = byte(word >> 24)
}

// patchTestBit rewrites a TBZ/TBNZ at pos to branch to target. bit is limited
// to W-register bits here, so the b5 field remains zero.
func (e *arm64emitter) patchTestBit(pos, target int, nonzero bool, rt, bit uint32) {
	word := uint32(0x36000000)
	if nonzero {
		word |= 1 << 24
	}
	word |= bit<<19 | (uint32((target-pos)/4)&0x3fff)<<5 | rt
	e.buf[pos] = byte(word)
	e.buf[pos+1] = byte(word >> 8)
	e.buf[pos+2] = byte(word >> 16)
	e.buf[pos+3] = byte(word >> 24)
}

const a64CondHS = 2 // unsigned >= (carry set): remain >= count

func (e *arm64emitter) moveImm(rd, imm uint32) {
	e.loadConst(0, imm)
	e.strW(0, rd)
	e.commitNZ()
}

func (e *arm64emitter) addImm(rd, imm uint32) {
	e.ldrW(0, rd)
	e.addsImm12(0, 0, imm)
	e.commitNZCV(false)
	e.strW(0, rd)
}

func (e *arm64emitter) subImm(rd, imm uint32) {
	e.ldrW(0, rd)
	e.subsImm12(0, 0, imm)
	e.commitNZCV(true)
	e.strW(0, rd)
}

func (e *arm64emitter) cmpImm(rd, imm uint32) {
	e.ldrW(0, rd)
	e.subsImm12(0, 0, imm)
	e.commitNZCV(true)
}

func (e *arm64emitter) addSub(rd, rs, rn uint32, immediate, subtract bool) {
	e.ldrW(0, rs)
	if immediate {
		if subtract {
			e.subsImm12(0, 0, rn)
		} else {
			e.addsImm12(0, 0, rn)
		}
	} else {
		e.ldrW(1, rn)
		if subtract {
			e.subsReg(0, 0, 1)
		} else {
			e.addsReg(0, 0, 1)
		}
	}
	e.commitNZCV(subtract)
	e.strW(0, rd)
}

// shiftImm emits LSL/LSR/ASR by a compile-time immediate; carry goes into W3 for
// commitNZC (which preserves V). Mirrors the interpreter's corner cases (imm 0
// encoding a shift of 32 for LSR/ASR, LSL #0 = MOV keeping C).
func (e *arm64emitter) shiftImm(rd, rs, op, shift uint32) {
	switch op {
	case 0: // LSL
		if shift == 0 { // result = value, carry = old C -> MOV + setNZ
			e.ldrW(0, rs)
			e.strW(0, rd)
			e.commitNZ()
			return
		}
		e.ldrW(0, rs)
		e.lsrI(3, 0, 32-shift) // carry = bit(32-shift)
		e.andMask(3, 3, a64Mask1)
		e.lslI(0, 0, shift)
		e.strW(0, rd)
		e.commitNZC()
	case 1: // LSR (imm 0 -> shift of 32)
		if shift == 0 {
			e.ldrW(0, rs)
			e.lsrI(3, 0, 31) // carry = bit31 (already isolated in bit 0)
			e.movz(0, 0)     // result = 0
			e.strW(0, rd)
			e.commitNZC()
			return
		}
		e.ldrW(0, rs)
		e.lsrI(3, 0, shift-1) // carry = bit(shift-1)
		e.andMask(3, 3, a64Mask1)
		e.lsrI(0, 0, shift)
		e.strW(0, rd)
		e.commitNZC()
	default: // op == 2, ASR (imm 0 -> shift of 32)
		if shift == 0 {
			e.ldrW(0, rs)
			e.asrI(0, 0, 31)          // result = 0 or 0xFFFFFFFF (sign)
			e.andMask(3, 0, a64Mask1) // carry = bit31 (== bit0 of the sign result)
			e.strW(0, rd)
			e.commitNZC()
			return
		}
		e.ldrW(0, rs)
		e.lsrI(3, 0, shift-1) // carry = bit(shift-1) of the original value
		e.andMask(3, 3, a64Mask1)
		e.asrI(0, 0, shift)
		e.strW(0, rd)
		e.commitNZC()
	}
}

// alu emits the register data-processing ops. Every sub-op is covered; the
// bool stays in the emitter contract for a host that cannot express one.
func (e *arm64emitter) alu(op, rd, rs uint32) bool {
	switch op {
	case 0x2, 0x3, 0x4, 0x7: // LSL/LSR/ASR/ROR by register
		e.shiftRegister(op, rd, rs)
	case 0x5: // ADC: host ADCS with PSTATE.C loaded from the guest CPSR
		e.ldrW(1, cpu.RegisterCPSR)
		e.msrNZCV(1)
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.adcsReg(0, 0, 1)
		e.commitNZCV(false)
		e.strW(0, rd)
	case 0x6: // SBC: host SBCS is Rd + ^Rs + C with C = !borrow, as on ARM32
		e.ldrW(1, cpu.RegisterCPSR)
		e.msrNZCV(1)
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.sbcsReg(0, 0, 1)
		e.commitNZCV(true)
		e.strW(0, rd)
	case 0x0: // AND
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.andReg(0, 0, 1)
		e.strW(0, rd)
		e.commitNZ()
	case 0x1: // EOR
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.eorReg(0, 0, 1)
		e.strW(0, rd)
		e.commitNZ()
	case 0x8: // TST (no writeback)
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.andReg(0, 0, 1)
		e.commitNZ()
	case 0x9: // NEG: 0 - Rs -> setNZCV
		e.ldrW(1, rs)
		e.subsReg(0, a64WZR, 1)
		e.commitNZCV(true)
		e.strW(0, rd)
	case 0xa: // CMP: Rd - Rs -> setNZCV (no writeback)
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.subsReg(0, 0, 1)
		e.commitNZCV(true)
	case 0xb: // CMN: Rd + Rs -> setNZCV (no writeback)
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.addsReg(0, 0, 1)
		e.commitNZCV(false)
	case 0xc: // ORR
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.orrReg(0, 0, 1)
		e.strW(0, rd)
		e.commitNZ()
	case 0xd: // MUL
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.mul(0, 0, 1)
		e.strW(0, rd)
		e.commitNZ()
	case 0xe: // BIC: Rd & ~Rs
		e.ldrW(0, rd)
		e.ldrW(1, rs)
		e.bicReg(0, 0, 1)
		e.strW(0, rd)
		e.commitNZ()
	case 0xf: // MVN: ~Rs
		e.ldrW(1, rs)
		e.mvn(0, 1)
		e.strW(0, rd)
		e.commitNZ()
	default:
		return false
	}
	return true
}

// shiftRegister emits LSL/LSR/ASR/ROR by the low byte of Rs (Thumb ALU
// 0x2/0x3/0x4/0x7), mirroring shiftLSL/shiftLSR/shiftASR/shiftROR. The shift
// runs on the 64-bit host register so the carry-out lands in a fixed bit for
// every amount 1..63: bit 32 after LSL, and bit 31 of the low half after
// LSR/ASR of the value placed in the high half. Amounts above 63 clamp to 63,
// which is already "every bit shifted out" (LSL/LSR: 0 with C=0; ASR: sign
// fill with C=sign), exactly the interpreter's >32 cases. ROR needs no clamp:
// RORV masks the count to five bits, which is the ARM rotation, and C is bit
// 31 of the result whether or not it rotated. An amount of 0 keeps the old C,
// selected at the end from the compare nothing in between disturbs.
func (e *arm64emitter) shiftRegister(op, rd, rs uint32) {
	e.ldrW(0, rd) // zero-extended into X0
	e.ldrW(1, rs)
	e.andMask(1, 1, a64MaskByte)
	e.ldrW(4, cpu.RegisterCPSR)
	e.lsrI(4, 4, 29)
	e.andMask(4, 4, a64Mask1) // W4 = old C
	if op != 0x7 {
		e.movz(2, 63)
		e.subsReg(a64WZR, 1, 2)
		e.csel(1, 2, 1, a64CondHI)
	}
	e.cmp0(1)
	switch op {
	case 0x2: // LSL: carry = bit 32 of the 64-bit product
		e.lslVX(0, 0, 1)
		e.lsrX32(3, 0)
		e.andMask(3, 3, a64Mask1)
	case 0x3: // LSR: value in the high half; carry = bit 31 of the low half
		e.lslX32(0, 0)
		e.lsrVX(0, 0, 1)
		e.lsrI(3, 0, 31)
		e.lsrX32(0, 0)
	case 0x4: // ASR: as LSR with the sign extended first
		e.sxtw(0, 0)
		e.lslX32(0, 0)
		e.asrVX(0, 0, 1)
		e.lsrI(3, 0, 31)
		e.lsrX32(0, 0)
	default: // 0x7 ROR: carry = bit 31 of the result
		e.rorV(0, 0, 1)
		e.lsrI(3, 0, 31)
	}
	e.csel(3, 4, 3, a64CondEQ)
	e.strW(0, rd)
	e.commitNZC()
}

func (e *arm64emitter) adjustStack(sub bool, offset uint32) {
	e.ldrW(0, cpu.RegisterSP)
	if sub {
		e.subImm12(0, 0, offset)
	} else {
		e.addImm12(0, 0, offset)
	}
	e.strW(0, cpu.RegisterSP)
}

func (e *arm64emitter) addSPImm(rd, offset uint32) {
	e.ldrW(0, cpu.RegisterSP)
	e.addImm12(0, 0, offset)
	e.strW(0, rd)
}

func (e *arm64emitter) setRegConst(rd, value uint32) {
	e.loadConst(0, value)
	e.strW(0, rd)
}

// gate: w0 = remain - count; if it borrowed (remain < count) exit with
// nativeStatusBudget (PC = startPC), else commit remain -= count and fall
// through. The exit block has a data-dependent size (loadConst is 1-2 words), so
// the skip branch is backpatched rather than using a fixed displacement.
func (e *arm64emitter) gate(count int, startPC uint32) {
	e.ldrRemain(0)
	e.subsImm12(0, 0, uint32(count)) // sets C=0 (borrow) when remain < count
	skip := e.mark()
	e.bCond(a64CondHS, 0) // placeholder: if remain >= count, skip the exit
	// exit_budget: leave remain unchanged, set PC=startPC, return Budget status.
	e.loadConst(1, startPC)
	e.strW(1, cpu.RegisterPC)
	e.movz(0, nativeStatusBudget)
	e.ret()
	e.patchBCond(skip, e.mark(), a64CondHS)
	// body_ok:
	e.strRemain(0) // commit remain -= count
	if e.activeCount != 0 {
		e.loadConst(1, uint32(count))
		e.strWoff(1, 14, 0)
	}
}

// interruptPoll uses an acquire load for the host-published line bitmap and
// exits at this guest instruction boundary only for an unmasked input. The Go
// dispatcher performs the architectural exception entry and FIQ priority.
func (e *arm64emitter) interruptPoll(pc uint32, retired int) {
	if e.interruptLines == 0 {
		return
	}
	e.ldarW(1, 13)
	noLines := e.mark()
	e.w(0) // cbz w1,continue
	e.ldrW(2, cpu.RegisterCPSR)

	noFIQ := e.mark()
	e.w(0) // tbz w1,#1,irq_test
	serviceFIQ := e.mark()
	e.w(0) // tbz w2,#6,service

	irqTest := e.mark()
	e.patchTestBit(noFIQ, irqTest, false, 1, uint32(cpu.InterruptFIQ))
	noIRQ := e.mark()
	e.w(0) // tbz w1,#0,continue
	maskedIRQ := e.mark()
	e.w(0) // tbnz w2,#7,continue

	service := e.mark()
	e.patchTestBit(serviceFIQ, service, false, 2, 6)
	e.loadConst(0, pc)
	e.strW(0, cpu.RegisterPC)
	e.loadConst(0, nativeInterruptStatus(retired))
	e.ret()

	continuation := e.mark()
	e.patchCBZ(noLines, continuation, 1)
	e.patchTestBit(noIRQ, continuation, false, 1, uint32(cpu.InterruptIRQ))
	e.patchTestBit(maskedIRQ, continuation, true, 2, 7)
}

func (e *arm64emitter) conditionStart(condition uint8) int {
	if condition >= 0xe {
		return -1
	}
	e.ldrW(1, cpu.RegisterCPSR)
	e.andMask(1, 1, a64MaskTop4)
	e.msrNZCV(1)
	site := e.mark()
	e.bCond(condition^1, 0)
	return site
}

func (e *arm64emitter) conditionEnd(site int) {
	if site >= 0 {
		e.patchBCond(site, e.mark(), uint8(e.buf[site]&0xf))
	}
}

func (e *arm64emitter) conditionalSlow(condition uint8, pc uint32, retired int) {
	site := e.conditionStart(condition)
	e.loadConst(0, pc)
	e.strW(0, cpu.RegisterPC)
	e.loadConst(0, nativeSlowStatus(retired))
	e.ret()
	e.conditionEnd(site)
}

func (e *arm64emitter) selfLoopUncond(gateOff int) {
	e.bUncond(gateOff - e.mark())
}

func (e *arm64emitter) selfLoopCond(cond uint8, gateOff int, nextPC uint32) {
	e.ldrW(1, cpu.RegisterCPSR)
	e.andMask(1, 1, a64MaskTop4)
	e.msrNZCV(1)
	e.bCond(cond, gateOff-e.mark()) // taken -> loop back to the gate
	// not taken: exit NORM at nextPC
	e.loadConst(0, nextPC)
	e.strW(0, cpu.RegisterPC)
	e.movz(0, nativeStatusNorm)
	e.ret()
}

func (e *arm64emitter) exitBranch(pc uint32) {
	e.loadConst(0, pc)
	e.strW(0, cpu.RegisterPC)
	e.movz(0, nativeStatusNorm)
	e.ret()
}

func (e *arm64emitter) exitCondBranch(cond uint8, takenPC, nextPC uint32) {
	e.ldrW(1, cpu.RegisterCPSR)
	e.andMask(1, 1, a64MaskTop4)
	e.msrNZCV(1)
	e.loadConst(2, takenPC)
	e.loadConst(3, nextPC)
	e.csel(0, 2, 3, cond) // W0 = cond ? taken : next
	e.strW(0, cpu.RegisterPC)
	e.movz(0, nativeStatusNorm)
	e.ret()
}

func (e *arm64emitter) exitLinked(slot uintptr, pc uint32) {
	e.loadConst64(0, uint64(slot))
	e.ldarX(0, 0)
	missing := e.mark()
	e.w(0) // cbz x0,fallback
	e.br(0)
	e.patchCBZX(missing, e.mark(), 0)
	e.exitBranch(pc)
}

func (e *arm64emitter) exitCondLinked(
	cond uint8, takenSlot uintptr, takenPC uint32, nextSlot uintptr, nextPC uint32,
) {
	e.ldrW(1, cpu.RegisterCPSR)
	e.andMask(1, 1, a64MaskTop4)
	e.msrNZCV(1)
	notTaken := e.mark()
	e.bCond(cond^1, 0)
	e.exitLinked(takenSlot, takenPC)
	e.patchBCond(notTaken, e.mark(), cond^1)
	e.exitLinked(nextSlot, nextPC)
}

// exitBranchLink is the BL terminator: LR and PC are both constants fixed when
// the block was translated.
func (e *arm64emitter) exitBranchLink(link, target uint32) {
	e.loadConst(0, link)
	e.strW(0, cpu.RegisterLR)
	e.loadConst(0, target)
	e.strW(0, cpu.RegisterPC)
	e.movz(0, nativeStatusNorm)
	e.ret()
}

func (e *arm64emitter) exitBranchLinkLinked(link uint32, slot uintptr, target uint32) {
	e.loadConst(0, link)
	e.strW(0, cpu.RegisterLR)
	e.exitLinked(slot, target)
}

// exitBranchExchange is the AArch64 counterpart of the x86-64 BX/BLX exit.
func (e *arm64emitter) exitBranchExchange(reg, pcValue, link uint32, writeLink bool) {
	if reg == cpu.RegisterPC {
		e.loadConst(0, pcValue)
	} else {
		e.ldrW(0, reg)
	}
	e.exitBranchExchangeValue(link, writeLink)
}

func (e *arm64emitter) exitLoadedPC() {
	e.ldrW(0, cpu.RegisterPC)
	e.exitBranchExchangeValue(0, false)
}

// exitBranchExchangeValue consumes the raw branch target in W0.
func (e *arm64emitter) exitBranchExchangeValue(link uint32, writeLink bool) {
	e.orrReg(1, a64WZR, 0) // w1 = target
	if writeLink {
		e.loadConst(0, link)
		e.strW(0, cpu.RegisterLR)
	}

	// CPSR.T = target & 1.
	e.ldrW(2, cpu.RegisterCPSR)
	e.loadConst(3, ^uint32(flagT))
	e.andReg(2, 2, 3)
	e.andMask(3, 1, a64Mask1)
	e.lslI(3, 3, 5)
	e.orrReg(2, 2, 3)
	e.strW(2, cpu.RegisterCPSR)

	// mask = 0xfffffffc | ((target & 1) << 1).
	e.andMask(3, 1, a64Mask1)
	e.lslI(3, 3, 1)
	e.loadConst(4, 0xfffffffc)
	e.orrReg(3, 3, 4)
	e.andReg(1, 1, 3)
	e.strW(1, cpu.RegisterPC)
	e.movz(0, nativeStatusMode)
	e.ret()
}

func (e *arm64emitter) exitBkpt(nextPC uint32) {
	e.loadConst(0, nextPC)
	e.strW(0, cpu.RegisterPC)
	e.movz(0, nativeStatusBKPT)
	e.ret()
}

// --- inline memory through the software TLB --------------------------------
//
// memory is the AArch64 counterpart of the x86-64 emitter's inline load/store
// (see native_emit_windows_amd64.go for the shared rationale): probe the
// software TLB (native_tlb.go) with the guest page and access host memory
// directly, instead of ending the block and letting the interpreter run the
// access. Registers used, all AAPCS64 caller-saved temporaries a leaf block may
// clobber: W0 = address then loaded value, W1 = guest page, W2 = table index
// then in-page offset, X3 = entry address then host page, W4 = tag then stored
// value. X11 (set by the prologue) is the table base.
//
// Both halves of the table live in one allocation, so a store simply probes at
// tlbWriteOffset; the emitted code never looks at permissions, because tlbNote
// installs a page in a half only when that half's access is legal for it.
func (e *arm64emitter) memory(m memAccess, pc uint32, retired int) {
	applyIndex := func() {
		if m.hasIndex {
			e.ldrW(1, m.index)
			switch m.indexShiftType {
			case 0:
				if m.indexShift != 0 {
					e.lslI(1, 1, uint32(m.indexShift))
				}
			case 1:
				if m.indexShift == 32 {
					e.movz(1, 0)
				} else {
					e.lsrI(1, 1, uint32(m.indexShift))
				}
			case 2:
				if m.indexShift == 32 {
					e.asrI(1, 1, 31)
				} else {
					e.asrI(1, 1, uint32(m.indexShift))
				}
			case 3:
				e.rorI(1, 1, uint32(m.indexShift))
			}
			if m.subtract {
				e.subsReg(0, 0, 1)
			} else {
				e.addReg(0, 0, 1)
			}
			return
		}
		if m.offset != 0 {
			if m.subtract {
				e.subImm12(0, 0, m.offset)
			} else {
				e.addImm12(0, 0, m.offset)
			}
		}
	}
	// 1. Effective address into W0, exactly as the interpreter computes it.
	if m.absolute {
		e.loadConst(0, m.offset)
	} else {
		e.ldrW(0, m.base)
		if !m.postIndex {
			applyIndex()
		}
	}

	if m.wordAlign {
		if !m.store {
			e.addImm12(5, 0, 0) // preserve the original byte lane
			e.lslI(5, 5, 3)     // variable rotate uses the low five bits
		}
		e.lsrI(0, 0, 2)
		e.lslI(0, 0, 2)
	}
	misses := e.probeTLB(m.store, uint32(m.size))

	// 2. Halfword and byte accesses remain linear. With CP15.A clear, word
	// addresses were aligned above and loads rotate by the original byte lane.
	// The signed loads use
	// the 64-bit-destination form; only the low word is written back, so it is
	// the same value the interpreter's int32(int16(...)) produces.
	if m.store {
		e.ldrW(4, m.rd)
		switch m.size {
		case 4:
			e.w(0xB8206800 | (2 << 16) | (3 << 5) | 4) // str  w4,[x3,x2]
		case 2:
			e.w(0x78206800 | (2 << 16) | (3 << 5) | 4) // strh w4,[x3,x2]
		default:
			e.w(0x38206800 | (2 << 16) | (3 << 5) | 4) // strb w4,[x3,x2]
		}
	} else {
		switch {
		case m.size == 4:
			e.w(0xB8606800 | (2 << 16) | (3 << 5)) // ldr   w0,[x3,x2]
			if m.wordAlign {
				e.rorV(0, 0, 5)
			}
		case m.size == 2 && m.signed:
			e.w(0x78A06800 | (2 << 16) | (3 << 5)) // ldrsh x0,[x3,x2]
		case m.size == 2:
			e.w(0x78606800 | (2 << 16) | (3 << 5)) // ldrh  w0,[x3,x2]
		case m.signed:
			e.w(0x38A06800 | (2 << 16) | (3 << 5)) // ldrsb x0,[x3,x2]
		default:
			e.w(0x38606800 | (2 << 16) | (3 << 5)) // ldrb  w0,[x3,x2]
		}
		e.strW(0, m.rd)
	}
	if m.writeback {
		// A load reuses W0 for its result. The decoder suppresses writeback
		// when rd==base, so reloading base still obtains the original value.
		e.ldrW(0, m.base)
		applyIndex()
		e.strW(0, m.base)
	}
	e.bailStub(pc, retired, misses)
}

// multi translates ARM/Thumb multi-register transfers: one probe covering the
// whole list, then a word per register at a fixed displacement, then optional
// base writeback.
// See multiAccess (native_common.go) for why the instruction is all-or-nothing.
func (e *arm64emitter) multi(m multiAccess, pc uint32, retired int) {
	span := uint32(4 * len(m.regs))
	e.ldrW(0, m.base)
	if m.startOffset < 0 {
		e.subImm12(0, 0, uint32(-m.startOffset))
	} else if m.startOffset > 0 {
		e.addImm12(0, 0, uint32(m.startOffset))
	}
	if m.wordAlign {
		// LDM/STM ignore address bits [1:0]; the words are not rotated.
		e.lsrI(0, 0, 2)
		e.lslI(0, 0, 2)
	}
	misses := e.probeTLB(m.store, span)
	e.addLSL64(3, 3, 2, 0) // x3 = host page + in-page offset
	for i, reg := range m.regs {
		offset := uint32(4 * i)
		if m.store {
			e.ldrW(4, reg)
			e.strWoff(4, 3, offset)
		} else {
			e.ldrWoff(4, 3, offset)
			e.strW(4, reg)
		}
	}
	if m.writeback {
		delta := m.writebackOffset
		if m.wordAlign {
			e.ldrW(0, m.base)
			delta += m.startOffset
		}
		if delta < 0 {
			e.subImm12(0, 0, uint32(-delta))
		} else if delta > 0 {
			e.addImm12(0, 0, uint32(delta))
		}
		e.strW(0, m.base)
	}
	e.bailStub(pc, retired, misses)
	if m.loadPC {
		e.exitLoadedPC()
	}
}

// probeTLB emits the software-TLB probe for an access of span bytes whose guest
// address is already in W0, leaving the host page pointer in X3 and the in-page
// offset in W2. It returns the forward-branch sites bailStub must patch.
//
// Registers, all AAPCS64 caller-saved temporaries a leaf block may clobber:
// W1 = guest page, W2 = table index then in-page offset, X3 = entry address
// then host page, W4 = scratch. X11 and X12 (set by the prologue) are the read
// and write half-tables. Permissions are not checked here, because tlbNote
// installs a page in a half only when that half's access is legal for it.
func (e *arm64emitter) probeTLB(store bool, span uint32) []int {
	table := uint32(11)
	if store {
		table = 12
	}
	e.lsrI(1, 0, tlbPageBits)      // w1 = guest page
	e.andMask(2, 1, a64MaskTLBSet) // w2 = page & set mask
	e.addLSL64(3, table, 2, 5)     // x3 = half-table + set*tlbSetBytes
	// Two ways per set: take way 0 on a match, else way 1, else bail. A hit
	// in way 0 skips the second compare, the miss branch, and the way select.
	e.ldrWoff(4, 3, 0)      // w4 = way 0 tag
	e.subsReg(a64WZR, 4, 1) // cmp w4, w1
	e.bCond(a64CondEQ, 20)  // b.eq found (+5 words: over ldr, cmp, b.ne, add)
	e.ldrWoff(4, 3, 16)     // w4 = way 1 tag
	e.subsReg(a64WZR, 4, 1) // cmp w4, w1
	misses := []int{e.mark()}
	e.w(0)                // placeholder: b.ne bail
	e.addImm12X(3, 3, 16) // x3 = way 1 entry
	// found:
	e.andMask(2, 0, a64MaskPageOff) // w2 = address & 0x3ff
	if span > 1 {
		e.subsImm12(a64WZR, 2, tlbPageSize-span) // cmp w2, #1024-span
		misses = append(misses, e.mark())
		e.w(0) // placeholder: b.hi bail
	}
	e.ldrXoff(3, 3, 8) // x3 = entry.host
	return misses
}

// bailStub closes an inline access: branch over the stub on success, then leave
// PC on this instruction and report how many instructions the block retired
// before it, so the Run loop can undo the gate's up-front subtraction.
func (e *arm64emitter) bailStub(pc uint32, retired int, misses []int) {
	skip := e.mark()
	e.w(0) // placeholder: b done
	bail := e.mark()
	if e.bailAddress != 0 {
		e.loadConst64(5, uint64(e.bailAddress))
		e.strWoff(0, 5, 0)
	}
	e.loadConst(0, pc)
	e.strW(0, cpu.RegisterPC)
	e.loadConst(0, nativeBailStatus(retired))
	e.ret()
	done := e.mark()
	for i, site := range misses {
		cond := uint8(a64CondNE)
		if i > 0 {
			cond = a64CondHI
		}
		e.patchBCond(site, bail, cond)
	}
	e.patchB(skip, done)
}

// highRegister is the AArch64 counterpart of the x86-64 emitter's
// high-register ADD/CMP/MOV (see native_emit_windows_amd64.go for the
// semantics). W0 holds the destination operand, W1 the source.
func (e *arm64emitter) highRegister(op, rd, rs, pcValue uint32) bool {
	if op == 3 || (rd == cpu.RegisterPC && op != 1) {
		return false
	}
	load := func(reg, gi uint32) {
		if gi == cpu.RegisterPC {
			e.loadConst(reg, pcValue)
		} else {
			e.ldrW(reg, gi)
		}
	}
	switch op {
	case 0: // ADD rd, rs (no flags)
		load(0, rd)
		load(1, rs)
		e.addReg(0, 0, 1)
		e.strW(0, rd)
	case 1: // CMP rd, rs -> setNZCV(sub), no writeback
		load(0, rd)
		load(1, rs)
		e.subsReg(0, 0, 1)
		e.commitNZCV(true)
	default: // 2: MOV rd, rs (no flags)
		load(0, rs)
		e.strW(0, rd)
	}
	return true
}

func (e *arm64emitter) armDataProcessing(op nativeARMDataOp) bool {
	if !nativeARMDataOpEmittable(op.opcode) {
		return false
	}
	load := func(host, guest uint32) {
		if guest == cpu.RegisterPC {
			e.loadConst(host, op.pcValue)
		} else {
			e.ldrW(host, guest)
		}
	}
	if op.shifterCarry {
		load(3, op.operand)
		switch op.shiftType {
		case 0: // LSL
			e.lsrI(3, 3, uint32(32-op.shift))
		case 1, 2: // LSR/ASR
			e.lsrI(3, 3, uint32(op.shift-1))
		case 3: // ROR
			e.rorI(3, 3, uint32(op.shift))
			e.lsrI(3, 3, 31)
		}
		e.andMask(3, 3, a64Mask1)
	}
	if op.shiftReg {
		load(3, op.operand)
		load(4, op.shiftRegister)
		e.andMask(4, 4, a64MaskByte)
		switch op.shiftType {
		case 0:
			e.lslV(3, 3, 4)
			e.subsImm12(a64WZR, 4, 32)
			e.csel(3, 3, a64WZR, 3) // count < 32 ? shifted : 0
		case 1:
			e.lsrV(3, 3, 4)
			e.subsImm12(a64WZR, 4, 32)
			e.csel(3, 3, a64WZR, 3)
		case 2:
			e.asrI(5, 3, 31)
			e.asrV(3, 3, 4)
			e.subsImm12(a64WZR, 4, 32)
			e.csel(3, 3, 5, 3) // count < 32 ? shifted : sign fill
		case 3:
			e.rorV(3, 3, 4)
		}
	}
	loadOperand := func(host uint32) {
		if op.shiftReg {
			e.orrReg(host, a64WZR, 3)
		} else if op.operandReg {
			load(host, op.operand)
		} else {
			e.loadConst(host, op.operand)
		}
		switch op.shiftType {
		case 0:
			if op.shift != 0 {
				e.lslI(host, host, uint32(op.shift))
			}
		case 1:
			if op.shift == 32 {
				e.movz(host, 0)
			} else {
				e.lsrI(host, host, uint32(op.shift))
			}
		case 2:
			if op.shift == 32 {
				e.asrI(host, host, 31)
			} else {
				e.asrI(host, host, uint32(op.shift))
			}
		case 3:
			e.rorI(host, host, uint32(op.shift))
		}
	}

	writes := op.opcode < 8 || op.opcode >= 12
	arithmetic := false
	subtract := false
	switch op.opcode {
	case 0: // AND
		load(0, op.rn)
		loadOperand(1)
		e.andReg(0, 0, 1)
	case 1: // EOR
		load(0, op.rn)
		loadOperand(1)
		e.eorReg(0, 0, 1)
	case 2, 10: // SUB / CMP
		load(0, op.rn)
		loadOperand(1)
		e.subsReg(0, 0, 1)
		arithmetic, subtract = true, true
	case 3: // RSB
		loadOperand(0)
		load(1, op.rn)
		e.subsReg(0, 0, 1)
		arithmetic, subtract = true, true
	case 4, 11: // ADD / CMN
		load(0, op.rn)
		loadOperand(1)
		if op.setFlags {
			e.addsReg(0, 0, 1)
		} else {
			e.addReg(0, 0, 1)
		}
		arithmetic = true
	case 5: // ADC
		load(0, op.rn)
		loadOperand(1)
		e.ldrW(4, cpu.RegisterCPSR)
		e.msrNZCV(4)
		e.adcsReg(0, 0, 1)
		arithmetic = true
	case 6: // SBC
		load(0, op.rn)
		loadOperand(1)
		e.ldrW(4, cpu.RegisterCPSR)
		e.msrNZCV(4)
		e.sbcsReg(0, 0, 1)
		arithmetic, subtract = true, true
	case 7: // RSC
		loadOperand(0)
		load(1, op.rn)
		e.ldrW(4, cpu.RegisterCPSR)
		e.msrNZCV(4)
		e.sbcsReg(0, 0, 1)
		arithmetic, subtract = true, true
	case 8: // TST
		load(0, op.rn)
		loadOperand(1)
		e.andReg(0, 0, 1)
	case 9: // TEQ
		load(0, op.rn)
		loadOperand(1)
		e.eorReg(0, 0, 1)
	case 12: // ORR
		load(0, op.rn)
		loadOperand(1)
		e.orrReg(0, 0, 1)
	case 13: // MOV
		loadOperand(0)
	case 14: // BIC
		load(0, op.rn)
		loadOperand(1)
		e.bicReg(0, 0, 1)
	case 15: // MVN
		loadOperand(1)
		e.mvn(0, 1)
	default:
		return false
	}
	if op.setFlags {
		if arithmetic {
			e.commitNZCV(subtract)
		} else if op.carry >= 0 {
			e.movz(3, uint32(op.carry))
			e.commitNZC()
		} else if op.shifterCarry {
			e.commitNZC()
		} else {
			e.commitNZ()
		}
	}
	if writes {
		e.strW(0, op.rd)
	}
	return true
}

func (e *arm64emitter) armMultiply(op nativeARMMultiply) {
	e.ldrW(0, op.rm)
	e.ldrW(1, op.rs)
	e.mul(0, 0, 1)
	if op.accumulate {
		e.ldrW(1, op.rn)
		e.addReg(0, 0, 1)
	}
	if op.setFlags {
		e.commitNZ()
	}
	e.strW(0, op.rd)
}
