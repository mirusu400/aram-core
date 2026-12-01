//go:build firmware_reference

package f3

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/system"
)

// Execute the original SPI setup and the original 186-entry segment packer.
// This is a driver fixture; its input bytes aren't a screenshot from reset.
func TestOriginalEPaperDriver(t *testing.T) {
	dir := os.Getenv("ARAM_MOTOROLA_F3_REFERENCE_DIR")
	if dir == "" {
		t.Skip("private F3 reference directory is unset")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	files, err := os.ReadDir(dir)
	check(err)
	var code []byte
	for _, f := range files {
		info, err := f.Info()
		check(err)
		if !info.Mode().IsRegular() || info.Size() != CodeSize {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		check(err)
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		if sum == BuiltinRegistry().profiles[0].PieceHashes[RoleCode] {
			code = data
			break
		}
	}
	if code == nil {
		t.Fatal("matching R3T621_G_15.38.19R code piece is missing")
	}
	bus := system.NewBus()
	check(bus.MapROM("original-code", CodeLoadAddress, code))
	const ram = 0x08000000
	check(bus.MapRAM("sram", ram, 0x50000))
	const ret = 0x07000000
	check(bus.MapROM("driver-return", ret, []byte{0, 0xbe}))
	d, err := mapEPaperSPI(bus)
	check(err)
	b := interpreter.New()
	defer b.Close()
	check(b.AttachSystemBus(bus))
	setup := func(arg uint32) {
		check(b.WriteRegister(cpu.RegisterCPSR, 0xd3))
		check(b.WriteRegister(cpu.RegisterSP, ram+0x50000))
		check(b.WriteRegister(cpu.RegisterLR, ret|1))
		check(b.WriteRegister(cpu.RegisterR0, arg))
	}
	setup(0)
	r := b.Run(context.Background(), 0x061c9d0c, cpu.ModeThumb, 256)
	if r.Reason != cpu.StopBreakpoint || r.Err != nil || d.setup1 != 0xb || d.setup2 != 0x8010 || d.control != 0x7c {
		t.Fatalf("original MSSPI setup %+v, regs %x %x %x", r, d.setup1, d.setup2, d.control)
	}
	const segments = ram + 0x1000
	// Drive bit 3 in the A6 bank as an independently identifiable input.
	check(bus.Write(segments+75, []byte{1}, cpu.PermissionWrite))
	setup(segments)
	pc := uint32(0x0611b818)
	for i := 0; i < 40000; i++ {
		if pc == 0x0611ba24 { // final refresh completed; next call is the OS delay
			// On this build the packer additionally inverts the fixed meter
			// electrodes when the normal theme byte is zero.
			want := [8]uint32{3: 0x0e4008, 4: 0x001d00}
			if d.Refreshes() != 1 || d.Banks() != want || d.Unplaced() != [8]uint32{} {
				t.Fatalf("original refreshes %d, banks %06x, unplaced %06x", d.Refreshes(), d.Banks(), d.Unplaced())
			}
			t.Logf("original native segment routine, %d instructions, banks %06x", i, d.Banks())
			return
		}
		r = b.Run(context.Background(), pc, cpu.ModeThumb, 1)
		if r.Err != nil {
			t.Fatalf("original PC %#x: %+v", pc, r)
		}
		pc = r.PC
	}
	t.Fatalf("original segment routine stopped before refresh at %#x", pc)
}
