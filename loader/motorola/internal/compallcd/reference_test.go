//go:build firmware_reference

package compallcd_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola"
	"github.com/mirusu400/aram-core/loader/motorola/internal/compallcd"
	"github.com/mirusu400/aram-core/system"
)

// Execute the original Thumb driver in isolation. The test harness dispatches
// subroutines with a stack, an enabled serial clock and a breakpoint return
// address. This verifies panel transfers independently of whole-board boot.
func TestOriginalPanelDrivers(t *testing.T) {
	for _, model := range []string{"C139", "C155"} {
		t.Run(model, func(t *testing.T) {
			path := os.Getenv("ARAM_MOTOROLA_" + model + "_REFERENCE")
			if path == "" {
				t.Skip("reference not configured")
			}
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			f, err := os.Open(path)
			check(err)
			defer f.Close()
			st, err := f.Stat()
			check(err)
			set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: f, Size: st.Size()}})
			check(err)
			pkg, err := motorola.Inspect(set)
			check(err)
			build, err := motorola.BuiltinRegistry().Match(pkg)
			check(err)
			if build.Model != model {
				t.Fatal("unexpected reference model")
			}
			img, err := motorola.Normalize(set, pkg)
			check(err)
			bus := system.NewBus()
			for i, s := range img.Segments {
				check(bus.MapROM(fmt.Sprintf("segment-%d", i), s.Address, s.Bytes))
			}
			const stack = 0x2000000
			const ret = 0x2010000
			check(bus.MapRAM("subroutine-stack", stack, 4096))
			check(bus.MapROM("return-breakpoint", ret, []byte{0x00, 0xbe}))
			d, err := compallcd.New(model)
			check(err)
			check(bus.MapMMIO("uwire", compallcd.Base, compallcd.Size, d))
			check(d.Write(8, system.Width16, 1))
			b := interpreter.New()
			defer b.Close()
			check(b.AttachSystemBus(driverBus{bus}))
			check(b.WriteRegister(cpu.RegisterCPSR, 0xd3))
			call := func(addr uint32) {
				t.Helper()
				check(b.WriteRegister(cpu.RegisterSP, stack+4096))
				check(b.WriteRegister(cpu.RegisterLR, ret|1))
				r := b.Run(context.Background(), addr, cpu.ModeThumb, 1_000_000)
				if r.Reason != cpu.StopBreakpoint || r.Err != nil || (r.PC != ret && r.PC != ret+2) {
					t.Fatalf("driver at %#x stopped at %#x after %d writes: %+v", addr, r.PC, d.PixelWrites(), r)
				}
			}
			if model == "C139" {
				call(0x195020)
				s := d.Snapshot()
				if s == nil || d.PixelWrites() != 96*64 || d.HasContent() {
					t.Fatal("expected exactly one uniform panel clear")
				}
				for y := 0; y < 64; y++ {
					for x := 0; x < 96; x++ {
						c := s.RGBAAt(x, y)
						if c.R != 0 || c.G != 0 || c.B != 0 || c.A != 255 {
							t.Fatal("incorrect original clear")
						}
					}
				}
			} else {
				// The driver's hardware-variant byte selects SSD1783 on E99.
				check(bus.MapRAM("ssd1783-variant", 0x0117299c, 4))
				pins, err := system.NewReadOnlyRegister(system.Width16, 0)
				check(err)
				check(bus.MapMMIO("gpio-input", 0xfffe4800, 2, pins))
				call(0x3c55cc)
				if d.PixelWrites() != 0 || d.Snapshot() != nil {
					t.Fatal("initialization produced pixels")
				}
				check(bus.MapRAM("lcd-driver-state", 0x0117034c, 2))
				call(0x3c6430) // E99 screen-clear subroutine
				s := d.Snapshot()
				if s == nil || d.PixelWrites() != 98*67 || d.HasContent() {
					t.Fatalf("panel clear: %d writes", d.PixelWrites())
				}
				for y := 0; y < 67; y++ {
					for x := 0; x < 98; x++ {
						c := s.RGBAAt(x, y)
						if c.R != 255 || c.G != 255 || c.B != 255 || c.A != 255 {
							t.Fatal("incorrect inverse-mode clear")
						}
					}
				}
			}
		})
	}
}

// Keep a missing test-harness mapping visible instead of taking a guest
// external abort into the original firmware's unrelated exception handler.
type driverBus struct{ cpu.MemoryBus }

func (b driverBus) Read(addr uint32, buf []byte, perm cpu.Permissions) error {
	if err := b.MemoryBus.Read(addr, buf, perm); err != nil {
		return fmt.Errorf("driver read at %#x: %v", addr, err)
	}
	return nil
}

func (b driverBus) Write(addr uint32, buf []byte, perm cpu.Permissions) error {
	if err := b.MemoryBus.Write(addr, buf, perm); err != nil {
		return fmt.Errorf("driver write at %#x: %v", addr, err)
	}
	return nil
}
