package f3

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

func TestDocumentedExceptionFetchesWithoutCapture(t *testing.T) {
	b := boardBus{Bus: system.NewBus()}
	for _, base := range []uint32{0, 0x09000000} {
		for offset := uint32(4); offset < BootVectorSize; offset += 4 {
			at := base + offset
			result, err := romprobe.RunBus(context.Background(), b, at, 1)
			if err != nil || result.CPU.Err != nil || result.CPU.Instructions != 1 || result.CPU.PC != at+8+0x08000000 {
				t.Fatalf("exception at %#x: %+v", at, result)
			}
			var data [4]byte
			if b.Read(at, data[:], cpu.PermissionRead) == nil || b.Read(at, data[:2], cpu.PermissionExecute) == nil {
				t.Fatalf("exposed unknown ROM data at %#x", at)
			}
		}
		var data [4]byte
		if b.Read(base, data[:], cpu.PermissionExecute) == nil || b.Read(base+BootVectorSize, data[:], cpu.PermissionExecute) == nil {
			t.Fatalf("executed unknown instruction at base %#x", base)
		}
	}
	// A supplied capture is authoritative even when it encodes the immediate
	// using a different rotation.
	var capture [BootVectorSize]byte
	binary.LittleEndian.PutUint32(capture[0x18:], 0xe28ff408)
	if err := mapBootVectors(b.Bus, capture[:]); err != nil {
		t.Fatal(err)
	}
	var data [4]byte
	if err := b.Read(0x18, data[:], cpu.PermissionExecute); err != nil || binary.LittleEndian.Uint32(data[:]) != 0xe28ff408 {
		t.Fatalf("lost supplied vector: %x, %v", data, err)
	}
}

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
