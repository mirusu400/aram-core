package romprobe

import (
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

type convergenceClock struct {
	ticks uint64
	quiet bool
}

func (*convergenceClock) ConnectCPU(system.InterruptLineSink) {}
func (c *convergenceClock) Advance(ticks uint64) error        { c.ticks += ticks; return nil }
func (c *convergenceClock) CanProveReadOnly(uint64) bool      { return c.quiet }

func TestClockedReadConvergence(t *testing.T) {
	code := []byte{1, 0, 0x8f, 0xe2, 0x10, 0xff, 0x2f, 0xe1, // ARM -> Thumb
		0x00, 0x20, 0x01, 0x88, 0x00, 0x21, 0x00, 0xbe} // MOVS R0,#0; LDRH; overwrite R1; BKPT
	for _, quiet := range []bool{true, false} {
		bus := system.NewBus()
		if err := bus.MapROM("code", 0x2000, code); err != nil {
			t.Fatal(err)
		}
		clock := &convergenceClock{quiet: quiet}
		s, err := NewSession(context.Background(), bus, 0x2000, clock)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		stop, err := s.Run(context.Background(), 32)
		if err != nil || stop.Fault == nil || clock.ticks != 3 || stop.Elapsed != 3 {
			t.Fatalf("initial fault %+v, %v", stop, err)
		}
		proof, err := s.ResolveRead(context.Background(), stop.Fault, HalfwordDomain{0, 1, 8}, 2, 29, bus.Read)
		if err != nil || (proof != nil) != quiet {
			t.Fatalf("quiet %t, got %+v, %v", quiet, proof, err)
		}
		if quiet {
			if s.retired.total != 5 || clock.ticks != 5 {
				t.Fatalf("proof clocks %d retired %d", clock.ticks, s.retired.total)
			}
		} else if s.retired.total != 3 || clock.ticks != 3 {
			t.Fatal("failed proof advanced clock")
		}
	}
}

func TestConstrainedHalfwordConvergence(t *testing.T) {
	const base = uint32(0x2000)
	for _, tc := range []struct {
		name   string
		insns  []uint16
		budget uint64
		want   bool
	}{
		{"same context", []uint16{0x2900, 0xd100, 0x6011, 0x2100, 0x2207}, 5, true},
		{"short instruction budget", []uint16{0x2900, 0xd100, 0x6011, 0x2100, 0x2207}, 4, false},
		// Only the middle candidate 2 executes the store. Endpoints alone
		// would appear equivalent. No speculative write may escape.
		{"middle value stores", []uint16{0x2902, 0xd100, 0x6011, 0x2100, 0x2207}, 5, false},
		{"register stays distinct", []uint16{0x2800, 0x2200, 0x2300, 0x2400}, 5, false},
		{"addresses differ", []uint16{0x780a, 0x2100, 0x2200, 0x2400}, 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bus := system.NewBus()
			code := []byte{1, 0, 0x8f, 0xe2, 0x10, 0xff, 0x2f, 0xe1} // ARM ADD R0,PC,#1; BX R0
			for _, op := range append(append([]uint16{0x2000, 0x8801}, tc.insns...), 0xbe00) {
				code = binary.LittleEndian.AppendUint16(code, op)
			}
			if err := bus.MapROM("fixture", base, code); err != nil {
				t.Fatal(err)
			}
			s, err := NewSession(context.Background(), bus, base, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			r, err := s.Run(context.Background(), 16)
			if err != nil || r.Fault == nil || r.Fault.PC != base+10 || r.CPU.Instructions != 3 {
				t.Fatalf("initial stop %+v, %v", r, err)
			}
			before, err := s.core.SaveContext()
			if err != nil {
				t.Fatal(err)
			}
			read := func(addr uint32, dst []byte, perm cpu.Permissions) error {
				if addr >= base {
					return bus.Read(addr, dst, perm)
				}
				if addr < 5 {
					clear(dst)
					return nil
				}
				return errors.New("unexpected address")
			}
			proof, err := s.ResolveRead(context.Background(), r.Fault, HalfwordDomain{0, 1, 3}, 5, tc.budget, read)
			if err != nil || (proof != nil) != tc.want {
				t.Fatalf("proof %+v err %v", proof, err)
			}
			if proof == nil {
				after, err := s.core.SaveContext()
				if err != nil || string(after) != string(before) {
					t.Fatal("failed trial changed live core")
				}
				return
			}
			if proof.PC != base+22 || proof.Instructions != 5 {
				t.Fatalf("unaccounted instructions %+v", proof)
			}
			next, err := s.Run(context.Background(), 8)
			if err != nil || next.CPU.Reason != cpu.StopBreakpoint || next.CPU.Instructions != 1 {
				t.Fatalf("resume %+v %v", next, err)
			}
		})
	}
}
