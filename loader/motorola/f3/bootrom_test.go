package f3

import (
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

func TestCapturedBootVectors(t *testing.T) {
	// Synthetic architectural vector table, used only to exercise validation.
	rom := make([]byte, BootROMSize)
	binary.LittleEndian.PutUint32(rom, 0xea000100)
	for i := 4; i < BootVectorSize; i += 4 {
		binary.LittleEndian.PutUint32(rom[i:], 0xe28ff302)
	}
	for _, n := range []int{BootVectorSize, BootROMSize} {
		if err := validateBootVectors(rom[:n]); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateBootVectors(rom[:BootVectorSize-1]); err == nil {
		t.Fatal("accepted a truncated exception vector")
	}
	bus := system.NewBus()
	if err := mapBootVectors(bus, rom[:BootVectorSize]); err != nil {
		t.Fatal(err)
	}
	for _, base := range []uint32{0, 0x09000000} {
		var word [4]byte
		if err := bus.Read(base, word[:], cpu.PermissionRead); err != nil || binary.LittleEndian.Uint32(word[:]) != 0xea000100 {
			t.Fatalf("vector at %#x: %x, %v", base, word, err)
		}
		if err := bus.Write(base, word[:], cpu.PermissionWrite); err == nil {
			t.Fatal("writable boot vector")
		}
		if err := bus.Read(base+BootVectorSize, word[:], cpu.PermissionRead); err == nil {
			t.Fatal("exposed secure ROM outside the vector table")
		}
	}
	rom[4] = 0
	if err := validateBootVectors(rom); err == nil {
		t.Fatal("accepted an incompatible exception vector")
	}
}
