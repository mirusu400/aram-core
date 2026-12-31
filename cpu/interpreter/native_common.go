package interpreter

import (
	"sync/atomic"
	"unsafe"

	"github.com/mirusu400/aram-core/cpu"
)

// This file holds the portable, build-tag-free pieces of the optional native
// JIT backend (see native_windows_amd64.go / native_android_arm64.go for the
// per-host machine-code emitters). It compiles on every target so the shared
// Backend struct, Run dispatch, and SMC/lifecycle hooks reference the same
// types everywhere; the emitters themselves are behind //go:build tags and a
// stub keeps non-native builds (Android arm64 cross-check aside) clean.
//
// The native JIT is ARAM's third CPU execution strategy behind the same
// cpu.Backend as the tree-walking interpreter (the accuracy oracle) and the
// pure-Go closure JIT. It translates straight ARM and Thumb runs into host
// machine code once, caches them, and re-runs them; supported RAM accesses use
// a guarded inline TLB and unsupported instructions fall back one at a time.
// It is validated bit-for-bit
// against the interpreter by cpu/conformance. Its value is speed on hosts where
// emitting native code beats Go dispatch; iOS (JIT forbidden) never compiles an
// emitter and always falls back to the precise interpreter.

const (
	nativeMaxBlock     = 256 // guest instructions per translated block
	nativeStatusNorm   = 0   // block completed; resume dispatch at regs[PC]
	nativeStatusBKPT   = 1   // block hit BKPT; stop with StopBreakpoint
	nativeStatusBudget = 2   // remaining budget < next block; interpret the tail
	nativeStatusBail   = 3   // software-TLB miss; interpret this one instruction
	nativeStatusIRQ    = 4   // serviceable IRQ/FIQ at an instruction boundary
	nativeStatusMode   = 5   // BX/BLX updated CPSR.T; synchronize the Go mode
	nativeStatusSlow   = 6   // promoted slow instruction whose condition passed
)

// nativeArenaSize is the executable arena's capacity: the bytes of translated
// code held before a flush drops every block.
//
// It is a working-set budget, not a memory-frugality knob. A flush re-emits the
// whole working set, so an arena smaller than a title's hot code turns
// translation into a permanent treadmill. The original 8 MiB held about 5900
// blocks, while 영웅서기3 steadily executes ~23000 (38 MiB of emitted code): it
// flushed and re-translated everything about every 30 frames, spending 45% of
// the frame in the translator. At 128 MiB it never flushes and the frame is
// 2.0x faster.
//
// The arena is reserved, not resident. The windows path commits it a chunk at a
// time and the mmap paths fault pages in on demand, so a title whose code fits
// in a megabyte (메이플스토리 uses 1.2 MiB) still occupies only that much.
const nativeArenaSize = uintptr(128 << 20)

// Fallback entries consume no executable bytes. Limit both mode maps so they
// cannot grow indefinitely while the executable arena stays below capacity.
const nativeBlockLimit = 128 << 10

// nativeBailStatus packs the block status a software-TLB miss returns: the low
// byte is nativeStatusBail and the rest is retired, the number of instructions
// the block had already retired when it bailed. The budget gate at the top of a
// block subtracts the WHOLE block's instruction count up front, so the Run loop
// needs retired to give back the part that never ran.
func nativeBailStatus(retired int) uint32 {
	return uint32(nativeStatusBail) | uint32(retired)<<8
}

func nativeInterruptStatus(retired int) uint32 {
	return uint32(nativeStatusIRQ) | uint32(retired)<<8
}

func nativeSlowStatus(retired int) uint32 {
	return uint32(nativeStatusSlow) | uint32(retired)<<8
}

func (b *Backend) refundNativeTail(status uintptr) {
	retired := uint32(status >> 8)
	if retired <= b.nativeActiveCount {
		b.nativeRemain += b.nativeActiveCount - retired
	}
}

func (b *Backend) interruptLinesBase() uintptr {
	if b.systemBus == nil {
		return 0
	}
	return uintptr(unsafe.Pointer(&b.interruptLines))
}

// memAccess describes one ARM or Thumb single load/store for the emitters'
// inline software-TLB path. wordAlign selects ARMv5's CP15.A-clear word
// semantics: align a 32-bit transfer down, and rotate an unaligned load by its
// original byte lane. postIndex leaves the access at the original base;
// writeback applies the decoded index/offset only after a successful access.
type memAccess struct {
	store          bool   // store rather than load
	size           uint8  // 1, 2 or 4 bytes
	signed         bool   // LDRSB/LDRSH sign-extend the loaded value
	rd             uint32 // value register
	base           uint32 // guest base register; RegisterSP for the SP-relative form
	index          uint32 // guest index register, when hasIndex
	hasIndex       bool
	indexShiftType uint8  // ARM register-offset LSL/LSR/ASR/ROR
	indexShift     uint8  // normalized immediate shift amount
	offset         uint32 // constant offset added to the base
	subtract       bool   // subtract index/offset from the base (ARM U=0)
	absolute       bool   // the address is exactly offset (PC-relative literal load)
	postIndex      bool   // access base, then apply index/offset for writeback
	writeback      bool   // commit the indexed address to base after a successful access
	wordAlign      bool   // CP15.A is clear: align words and rotate word loads
}

// multiAccess describes one ARM or Thumb multi-register transfer for the
// emitters' inline path. The whole list is a contiguous run of words from one
// start address, so it costs a single software-TLB probe plus a range check
// covering every word - anything that would leave the page bails and the
// interpreter services the whole instruction. startOffset is relative to the
// original base; writebackOffset is relative to that adjusted start address.
//
// Bailing on the whole instruction is what keeps a partial fault exact: the
// interpreter transfers one word at a time and stops at the first bad address,
// leaving the earlier words written and the base register not yet updated. The
// inline path only runs when no word can fault, so it is all-or-nothing.
type multiAccess struct {
	store           bool     // store the list rather than load it
	regs            []uint32 // guest registers in ascending transfer order
	base            uint32   // base register (RegisterSP for PUSH/POP)
	startOffset     int32    // transfer start relative to the original base
	writeback       bool     // write a final address back to base
	writebackOffset int32    // final base relative to the transfer start
	loadPC          bool     // final loaded word branches and may switch ARM/Thumb
	wordAlign       bool     // CP15.A is clear: align each transferred word
}

// nativeARMDataOp is the decoded subset shared by the x86-64 and AArch64 ARM
// emitters. operand is either a translation-time constant or one unshifted
// guest register. carry is -1 when a logical flag update preserves C, or 0/1
// when a rotated immediate supplies a known shifter carry-out.
type nativeARMDataOp struct {
	opcode        uint8
	setFlags      bool
	rd            uint32
	rn            uint32
	operand       uint32
	operandReg    bool
	shiftType     uint8 // ARM immediate register shift: LSL/LSR/ASR/ROR
	shift         uint8 // normalized amount (LSR/ASR #0 become 32)
	shiftReg      bool  // shift count comes from the low byte of shiftRegister
	shiftRegister uint32
	pcValue       uint32
	carry         int8
	shifterCarry  bool // derive C from a non-zero immediate register shift
}

type nativeARMMultiply struct {
	accumulate bool
	setFlags   bool
	rd         uint32
	rn         uint32
	rs         uint32
	rm         uint32
}

// nativeARMDataOpEmittable is the single authority on which data-processing
// opcodes armDataProcessing covers, consulted by the decoder before it opens a
// condition site and by both emitters as their own guard. The two must not
// drift: conditionStart emits a branch that only conditionEnd supplies a target
// for, so an emitter that declined after the site opened would leave that
// branch unpatched - a harmless fall-through on x86-64, but a branch-to-itself
// (a guest hang, not a fault) on AArch64.
func nativeARMDataOpEmittable(opcode uint8) bool {
	return opcode < 16
}

// emitter appends host machine code for one translated Thumb instruction at a
// time. Each method hides the host's scratch-register choreography; the decoder
// (emitThumb, native_jit.go) only extracts operand fields and calls these. A
// block is a leaf host function that takes &regs[0], mutates the 17-word
// register file in place (regs[16] is CPSR with eager N/Z/C/V), and returns a
// status (see nativeStatus*). Register/ALU classes update flags to match the
// interpreter exactly. Direct RAM memory ops use a guarded software TLB;
// MMIO, faults, mode switches, and unhandled ops bail before side effects, so
// a native block never faults midway through an instruction.
//
// It lives here (all platforms) rather than in the build-tagged JIT core so the
// arm64 encoder ??whose bytes are pure Go and are unit-tested on the amd64 dev
// host ??can implement and assert it without an android build. Only the JIT
// core that consumes an emitter is build-tagged to the native hosts.
type emitter interface {
	prologue()           // set up the base registers (regs ptr in RCX/X0, remain ptr in RDX/X1)
	mark() int           // current code length, for computing internal jump displacements
	appendCode(b []byte) // splice a body emitter's bytes into this one

	// gate is the per-block budget check emitted at the loop header (after the
	// prologue). If the remaining instruction budget is < count it exits with
	// nativeStatusBudget (PC left at startPC); otherwise it subtracts count and
	// falls through into the body. A self-loop's back-edge jumps to this offset,
	// so the budget is re-checked every iteration and the loop stops exactly.
	gate(count int, startPC uint32)

	// interruptPoll is emitted before each guest instruction in a whole-system
	// block. It exits with PC at that instruction and reports how many earlier
	// instructions retired when an asserted IRQ/FIQ is not masked in CPSR.
	// Application blocks omit it entirely.
	interruptPoll(pc uint32, retired int)
	conditionStart(condition uint8) int
	conditionEnd(site int)
	conditionalSlow(condition uint8, pc uint32, retired int)

	// commitFlags says whether the body ops that follow write the condition
	// flags they produce. The decoder turns it off for an instruction whose
	// flags are overwritten before any exit from the block could show them.
	commitFlags(commit bool)

	// Body ops (non-terminators) reproduce the interpreter's semantics exactly.
	moveImm(rd, imm uint32)                             // MOVS rd,#imm      -> setNZ
	addImm(rd, imm uint32)                              // ADDS rd,#imm      -> setNZCV
	subImm(rd, imm uint32)                              // SUBS rd,#imm      -> setNZCV
	cmpImm(rd, imm uint32)                              // CMP  rd,#imm      -> setNZCV (no writeback)
	addSub(rd, rs, rn uint32, immediate, subtract bool) // ADD/SUB           -> setNZCV
	shiftImm(rd, rs, op, shift uint32)                  // LSL/LSR/ASR #imm  -> setNZC
	alu(op, rd, rs uint32) bool                         // data-processing; false = bail (unhandled sub-op)
	adjustStack(sub bool, offset uint32)                // ADD/SUB SP,#imm   (no flags)
	addSPImm(rd, offset uint32)                         // rd = SP + imm     (no flags)
	setRegConst(rd, value uint32)                       // rd = const        (no flags; PC-relative add)

	// highRegister translates the ADD/CMP/MOV forms that can name a high
	// register. pcValue is what reading R15 yields here (the interpreter's
	// instruction address + 4). It returns false, emitting nothing, for the
	// forms that are really branches - BX/BLX, and ADD/MOV writing PC - which
	// stay with the interpreter. These are worth translating because they end
	// nearly half of all blocks otherwise, and a block that ends is a full
	// dispatch round trip.
	highRegister(op, rd, rs, pcValue uint32) bool
	armDataProcessing(op nativeARMDataOp) bool
	armMultiply(op nativeARMMultiply)

	// memory translates one single load/store inline through the software TLB
	// (native_tlb.go): address computation, a direct-mapped page probe, a
	// page-crossing check, then the host access. On a miss the emitted code
	// leaves PC at pc and returns nativeBailStatus(retired), so the Run loop
	// restores the budget the gate over-subtracted and hands exactly this
	// instruction to the interpreter - which installs the page, so the next
	// execution hits. Nothing else in the block is disturbed, so a bail is a
	// slow path, never a correctness fork.
	memory(a memAccess, pc uint32, retired int)

	// multi translates one PUSH/POP/STMIA/LDMIA inline, with the same probe,
	// bail and budget-restore contract as memory. Function prologues and
	// epilogues are the single largest remaining source of block terminations,
	// and each one that stays untranslated costs a full dispatch round trip.
	multi(a multiAccess, pc uint32, retired int)

	// Terminators end a block. exit* set PC and return to the Go dispatcher;
	// selfLoop* jump back to the gate offset (staying in native code).
	selfLoopUncond(gateOff int)                          // B to own start: jump to gate
	selfLoopCond(cond uint8, gateOff int, nextPC uint32) // Bcc to own start: taken->gate, else exit at nextPC
	exitBranch(pc uint32)                                // set PC=pc, return NORM
	exitCondBranch(cond uint8, takenPC, nextPC uint32)   // external Bcc: PC = cond?taken:next, return NORM
	exitLinked(slot uintptr, pc uint32)                  // jump to a published target gate, else dispatch
	exitCondLinked(cond uint8, takenSlot uintptr, takenPC uint32, nextSlot uintptr, nextPC uint32)
	exitBkpt(nextPC uint32)             // set PC=nextPC, return BKPT
	exitBranchLink(link, target uint32) // BL: LR=link, PC=target, return NORM
	exitBranchLinkLinked(link uint32, slot uintptr, target uint32)
	exitBranchExchange(reg, pcValue, link uint32, writeLink bool)
	exitLoadedPC() // branch-exchange through the raw value loaded into regs[PC]

	code() []byte // finished block bytes
}

// codeArena is a fixed executable-memory region a native emitter fills with
// translated blocks by bumping off. The three closures are installed by the
// per-host constructor (they wrap VirtualProtect/mprotect and VirtualFree/munmap)
// so the portable lifecycle hooks below can flip protection and release memory
// without importing an OS package here. A nil arena means the native JIT is not
// active on this backend.
type codeArena struct {
	base uintptr // start of the executable mapping
	size uintptr // total bytes reserved
	off  uintptr // next free byte (bump allocator)
	mem  []byte  // backing slice when the host maps one (android mmap); nil on windows

	// commit makes [0,end) usable on a host that reserves the arena without
	// backing it (windows). It reports whether the range is now committed; a
	// host that commits the whole arena up front leaves it nil.
	commit func(end uintptr) bool
	// release returns the mapping to the OS.
	release func()
}

// reserve makes sure the arena is backed up to off+n, growing the committed
// prefix in chunks so a large reservation costs only the pages a title actually
// fills. It reports false when the arena is full or the host refuses to back
// the range.
func (a *codeArena) reserve(off, n uintptr) bool {
	if off+n > a.size {
		return false
	}
	if a.commit == nil {
		return true
	}
	return a.commit(off + n)
}

// nativeBlock is one translated straight-line ARM or Thumb run: entry is the host
// address to call (via the per-host callBlock), and count is the number of
// guest instructions it retires. A native block always terminates at the first
// control-flow instruction (or right before an untranslatable one), so it
// retires exactly count instructions on every invocation ??the invariant the
// Run loop relies on to account retired instructions without the block
// reporting them.
type nativeBlock struct {
	start uint32
	end   uint32
	mode  cpu.Mode
	count int
	entry uintptr
	gate  uintptr
}

type nativeLinkKey struct {
	mode cpu.Mode
	pc   uint32
}

type nativeSlowState struct {
	address  uint32
	count    uint8
	resident bool
}

const nativeSlowThreshold = 3

// nativeCacheSize is the two-way dispatch cache set count: a power of two so
// the index is a mask, sized like the pure-Go JIT's equivalent.
const nativeCacheSize = 8192

// nativeCacheEntry mirrors jitCacheEntry. valid makes a nil native translation
// cacheable and also prevents the zero-value PC/generation pair from looking
// like a hit before the first translation.
type nativeCacheEntry struct {
	block *nativeBlock
	gen   uint64
	pc    uint32
	valid bool
}

type nativeCacheSet [2]nativeCacheEntry

func (set *nativeCacheSet) lookup(pc uint32, gen uint64) (*nativeBlock, bool) {
	if entry := &set[0]; entry.valid && entry.pc == pc && entry.gen == gen {
		return entry.block, true
	}
	if entry := &set[1]; entry.valid && entry.pc == pc && entry.gen == gen {
		set[0], set[1] = set[1], set[0]
		return set[0].block, true
	}
	return nil, false
}

func (set *nativeCacheSet) store(pc uint32, gen uint64, block *nativeBlock) {
	set[1] = set[0]
	set[0] = nativeCacheEntry{block: block, gen: gen, pc: pc, valid: true}
}

// nativeCodePageWords covers the whole 32-bit guest address space at 4 KiB
// granularity: 2^20 pages, one bit each.
const nativeCodePageWords = (1 << 20) / 64

// recordNativeCode tracks the exact span for self-modifying writes. Write
// TLB entries cover pages, so extending the span inside an already protected
// page cannot make another entry stale. Only newly translated pages need a
// write-side flush, before the block can be entered.
func (b *Backend) recordNativeCode(pc, end uint32) {
	b.nativeCodeLo = min(b.nativeCodeLo, pc)
	b.nativeCodeHi = max(b.nativeCodeHi, end)
	if b.markCodePages(pc, end-pc) {
		b.tlbClearWrite()
	}
}

// markCodePages records that [address, address+size) now holds translated code
// and reports whether any page became code for the first time.
func (b *Backend) markCodePages(address, size uint32) bool {
	if b.nativeCodePages == nil || size == 0 {
		return false
	}
	changed := false
	last := (uint64(address) + uint64(size) - 1) >> codePageBits
	for page := uint64(address) >> codePageBits; page <= last; page++ {
		mask := uint64(1) << (page & 63)
		word := &b.nativeCodePages[page>>6]
		if *word&mask == 0 {
			*word |= mask
			changed = true
		}
	}
	return changed
}

// hasCodePages reports whether any page overlapping [address, address+size)
// holds translated code. This is what separates a genuine self-modifying write
// from the guest blitter writing pixels into the same executable image.
func (b *Backend) hasCodePages(address, size uint32) bool {
	if b.nativeCodePages == nil {
		return true // no bitmap: fall back to invalidating
	}
	if size == 0 {
		return false
	}
	last := (uint64(address) + uint64(size) - 1) >> codePageBits
	for page := uint64(address) >> codePageBits; page <= last; page++ {
		if b.nativeCodePages[page>>6]&(1<<(page&63)) != 0 {
			return true
		}
	}
	return false
}

// nativeInvalidate drops every translated block and rewinds the code arena so
// the memory is reused. It runs on a guest write into executable memory
// (self-modifying / freshly loaded code) and on a remap, mirroring the pure-Go
// JIT's clear(b.jitBlocks). It never runs while a block executes: a native block
// can only store to a page the software TLB's write half holds, and that half
// never holds a page overlapping translated code, so any store that can reach
// here is on the interpreter path with no block on the host stack.
func (b *Backend) nativeInvalidate() {
	if b.nativeBlocks == nil {
		return
	}
	clear(b.nativeBlocks)
	clear(b.nativeBlockPages)
	clear(b.nativeARMBlocks)
	clear(b.nativeARMBlockPages)
	clear(b.nativeLinks)
	clear(b.nativeSlow)
	b.nativeGen++
	clear(b.nativeCodePages)
	b.nativeCodeLo, b.nativeCodeHi = ^uint32(0), 0
	if b.nativeArena != nil {
		if b.nativeArena.off != 0 {
			b.executionStatistics.NativeArenaResets++
		}
		b.nativeArena.off = 0
	}
}

// See cacheJITBlock: a native block map and its page index move together.
func (b *Backend) cacheNativeBlock(pc uint32, block *nativeBlock) {
	b.nativeBlocks[pc] = block
	b.nativeBlockPages.add(pc)
	b.recordTranslatedNativeBlock(block)
}

func (b *Backend) cacheNativeARMBlock(pc uint32, block *nativeBlock) {
	b.nativeARMBlocks[pc] = block
	b.nativeARMBlockPages.add(pc)
	b.recordTranslatedNativeBlock(block)
}

func (b *Backend) reserveNativeCacheEntry() {
	if len(b.nativeBlocks)+len(b.nativeARMBlocks) >= nativeBlockLimit {
		b.nativeInvalidate()
	}
}

func (b *Backend) recordTranslatedNativeBlock(block *nativeBlock) {
	if block == nil {
		return
	}
	b.executionStatistics.TranslatedBlocks++
	b.executionStatistics.TranslatedGuestBytes += uint64(block.end - block.start)
}

func (b *Backend) nativeLinkSlot(mode cpu.Mode, pc uint32) uintptr {
	key := nativeLinkKey{mode: mode, pc: pc}
	if slot := b.nativeLinks[key]; slot != nil {
		return uintptr(unsafe.Pointer(slot))
	}
	slot := new(atomic.Uintptr)
	b.nativeLinks[key] = slot
	return uintptr(unsafe.Pointer(slot))
}

func (b *Backend) publishNativeLink(mode cpu.Mode, pc uint32, gate uintptr) {
	key := nativeLinkKey{mode: mode, pc: pc}
	slot := b.nativeLinks[key]
	if slot == nil {
		slot = new(atomic.Uintptr)
		b.nativeLinks[key] = slot
	}
	slot.Store(gate)
}

func (b *Backend) clearNativeLink(mode cpu.Mode, pc uint32) {
	if slot := b.nativeLinks[nativeLinkKey{mode: mode, pc: pc}]; slot != nil {
		slot.Store(0)
	}
}

func rangesOverlap(start, end, address, size uint32) bool {
	return size != 0 && uint64(start) < uint64(address)+uint64(size) && uint64(end) > uint64(address)
}

func widthRangeOverlap(start, width, address, size uint32) bool {
	return size != 0 && uint64(start) < uint64(address)+uint64(size) &&
		uint64(start)+uint64(width) > uint64(address)
}

// nativeInvalidateRange removes only blocks whose decoded guest bytes overlap
// the changed range. Emitted bytes remain in the bump arena until the next full
// flush; incoming direct links are disabled before the map entries disappear.
func (b *Backend) nativeInvalidateRange(address, size uint32) bool {
	changed := false
	drop := func(
		blocks map[uint32]*nativeBlock, mode cpu.Mode, width uint32,
	) func(uint32) bool {
		return func(pc uint32) bool {
			block, present := blocks[pc]
			if !present {
				return true // stale index entry: compact it away
			}
			overlaps := widthRangeOverlap(pc, width, address, size)
			if block != nil {
				overlaps = rangesOverlap(block.start, block.end, address, size)
			}
			if !overlaps {
				return false
			}
			// Disable incoming direct links before the target disappears, so no
			// executing block can jump into a gate that is about to be reused.
			b.clearNativeLink(mode, pc)
			delete(blocks, pc)
			changed = true
			return true
		}
	}
	b.nativeBlockPages.scan(address, size, drop(b.nativeBlocks, cpu.ModeThumb, 2))
	b.nativeARMBlockPages.scan(address, size, drop(b.nativeARMBlocks, cpu.ModeARM, 4))
	if changed {
		b.nativeGen++
	}
	return changed
}

// tlbResidency answers which halves of the TLB hold address's page: bit 0 the
// read half, bit 1 the write half.
func (b *Backend) tlbResidency(address uint32) uint8 {
	residency := uint8(0)
	if b.tlbHit(address, cpu.PermissionRead) {
		residency |= 1
	}
	if b.tlbHit(address, cpu.PermissionWrite) {
		residency |= 2
	}
	return residency
}

// noteNativeBail records one TLB miss at pc. before is tlbResidency(address)
// sampled ahead of the interpreter fallback that has since run.
func (b *Backend) noteNativeBail(mode cpu.Mode, pc, address uint32, before uint8) {
	key := nativeLinkKey{mode: mode, pc: pc}
	state := b.nativeSlow[key]
	after := b.tlbResidency(address)
	resident := after != 0
	// A fallback that installed the page was TLB warm-up: the entry was never
	// there, or a flush or an eviction took it, and the next pass runs
	// natively. Translating any new code page empties the whole write half, so
	// counting those misses retired every fixed-address store a little at a
	// time, and nothing short of a full invalidation brought one back (issue
	// #668). The first miss on a resident page is given the same benefit. A
	// bail that installs nothing is persistent - a page-crossing check, a
	// deliberately non-writable code page, or MMIO, which never becomes
	// resident - and counts toward the interpreter-boundary threshold.
	installed := after&^before != 0
	if installed || (resident && (!state.resident || state.address != address)) {
		state.count = 0
	} else if state.count < nativeSlowThreshold {
		state.count++
	}
	state.address, state.resident = address, resident
	b.nativeSlow[key] = state
	if state.count == nativeSlowThreshold {
		width := uint32(2)
		if mode == cpu.ModeARM {
			width = 4
		}
		b.nativeInvalidateRange(pc, width)
	}
}

func (b *Backend) nativeSlowAt(mode cpu.Mode, pc uint32) bool {
	return b.nativeSlow[nativeLinkKey{mode: mode, pc: pc}].count >= nativeSlowThreshold
}

// nativeCloseArena releases the executable mapping. It is called from Close.
func (b *Backend) nativeCloseArena() {
	if b.nativeArena != nil && b.nativeArena.release != nil {
		b.nativeArena.release()
	}
	b.nativeArena = nil
}
