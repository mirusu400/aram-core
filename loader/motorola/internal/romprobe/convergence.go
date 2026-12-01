package romprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
)

// HalfwordDomain describes a missing, side-effect-free ROM halfword whose
// possible values have an independently known, inclusive bound.
type HalfwordDomain struct {
	Address  uint32
	Min, Max uint16
}

var errTrialAccess = errors.New("access outside read-only convergence trial")

type trialRead struct {
	addr uint32
	perm cpu.Permissions
	size int
	data [4]byte
}

type trialBus struct {
	domain                    HalfwordDomain
	pureRead                  func(uint32, []byte, cpu.Permissions) error
	value                     uint16
	reads                     []trialRead
	cursor                    int
	record, observed, invalid bool
}

func (b *trialBus) Read(addr uint32, dst []byte, perm cpu.Permissions) error {
	if len(dst) > 4 {
		b.invalid = true
		return errTrialAccess
	}
	r := trialRead{addr: addr, perm: perm, size: len(dst)}
	uncertain := addr == b.domain.Address && len(dst) == 2 && perm == cpu.PermissionRead
	if b.record {
		if !uncertain {
			if err := b.pureRead(addr, r.data[:len(dst)], perm); err != nil {
				b.invalid = true
				return errTrialAccess
			}
		}
		b.reads = append(b.reads, r)
	} else {
		if b.cursor >= len(b.reads) {
			b.invalid = true
			return errTrialAccess
		}
		next := b.reads[b.cursor]
		if addr != next.addr || perm != next.perm || len(dst) != next.size {
			b.invalid = true
			return errTrialAccess
		}
		r = next
	}
	b.cursor++
	copy(dst, r.data[:len(dst)])
	if uncertain {
		binary.LittleEndian.PutUint16(dst, b.value)
		b.observed = true
	}
	return nil
}

func (b *trialBus) Write(uint32, []byte, cpu.Permissions) error {
	b.invalid = true
	return errTrialAccess
}

// ResolveRead tries every documented halfword value in an isolated interpreter.
// It can resume a clockless, interrupt-masked session only if the original
// guest instructions produce the same complete architectural context and bus
// accesses for every candidate, without any guest writes. pureRead must only
// expose passive code or plain memory, and must reject MMIO. No candidate is
// ever mapped onto the live bus. A short budget retains the original fault.
func (s *Session) ResolveRead(ctx context.Context, fault *Fault, domain HalfwordDomain, window, remaining uint64, pureRead func(uint32, []byte, cpu.Permissions) error) (*cpu.Result, error) {
	if ctx == nil || s.core == nil || !s.stopped || pureRead == nil {
		return nil, nil
	}
	if fault == nil || fault.Address != domain.Address || fault.Width != 2 ||
		fault.Permission != cpu.PermissionRead || fault.Mode != cpu.ModeThumb {
		return nil, nil
	}
	if domain.Min > domain.Max || remaining < window || window == 0 || window > 8 {
		return nil, nil
	}
	if s.clock != nil {
		// A board may opt in only while no device can change the passive
		// memory, interrupt lines, or clock gate during the entire trial.
		passive, ok := s.clock.(interface{ CanProveReadOnly(uint64) bool })
		if !ok || !passive.CanProveReadOnly(window) {
			return nil, nil
		}
	}
	// The interpreter advances the Thumb fetch PC before issuing a data
	// access. A faulting LDRH has not retired or changed its destination.
	pc := fault.PC
	fetchPC, err := s.core.ReadRegister(cpu.RegisterPC)
	if err != nil || fetchPC != pc+2 {
		return nil, err
	}
	cpsr, err := s.core.ReadRegister(cpu.RegisterCPSR)
	if err != nil || cpsr&0xe0 != 0xe0 {
		return nil, err
	}
	// A failed Thumb LDRH has no writeback or partially completed stores.
	// Other instructions may already have changed state before a bus fault.
	var first [2]byte
	if err := pureRead(pc, first[:], cpu.PermissionExecute); err != nil {
		return nil, nil
	}
	op := binary.LittleEndian.Uint16(first[:])
	if op&0xf800 != 0x8800 && op&0xfe00 != 0x5a00 {
		return nil, nil
	}
	start, err := s.core.SaveContext()
	if err != nil {
		return nil, err
	}
	tb := trialBus{domain: domain, pureRead: pureRead}
	shadow := interpreter.NewWithARMv4TLoads()
	defer shadow.Close()
	if err = shadow.AttachSystemBus(&tb); err != nil {
		return nil, err
	}
	var common []byte
	var path [8]uint32
	var nextPC uint32
	for v := uint32(domain.Min); v <= uint32(domain.Max); v++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tb.value, tb.cursor, tb.observed, tb.record = uint16(v), 0, false, common == nil
		if err = shadow.RestoreContext(start); err != nil {
			return nil, err
		}
		nextPC = pc
		for step := uint64(0); step < window; step++ {
			if tb.record {
				path[step] = nextPC
			} else if path[step] != nextPC {
				return nil, nil
			}
			r := shadow.Run(ctx, nextPC, cpu.ModeThumb, 1)
			if r.Reason != cpu.StopBudget || r.Instructions != 1 || r.Err != nil || tb.invalid || step == 0 && !tb.observed {
				return nil, ctx.Err()
			}
			status, err := shadow.ReadRegister(cpu.RegisterCPSR)
			if err != nil || status&0xff != cpsr&0xff {
				return nil, err
			}
			nextPC = r.PC
		}
		if !tb.observed || tb.cursor != len(tb.reads) {
			return nil, nil
		}
		end, err := shadow.SaveContext()
		if err != nil {
			return nil, err
		}
		if common == nil {
			common = end
		} else if !bytes.Equal(common, end) {
			return nil, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.core.RestoreContext(common); err != nil {
		return nil, err
	}
	s.retired.total += window
	s.pc, s.mode, s.stopped = nextPC, cpu.ModeThumb, false
	result := &cpu.Result{Reason: cpu.StopBudget, PC: nextPC, Instructions: window}
	if s.clock != nil {
		if err := s.clock.Advance(window); err != nil {
			s.stopped = true
			result.Reason, result.Err = cpu.StopFault, err
		}
	}
	return result, nil
}
