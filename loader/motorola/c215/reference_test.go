package c215

import (
	"context"
	"encoding/binary"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
)

func TestC2150321PrivateReference(t *testing.T) {
	path := os.Getenv("ARAM_MOTOROLA_C215_REFERENCE")
	if path == "" {
		t.Skip("ARAM_MOTOROLA_C215_REFERENCE is not configured")
	}
	file, err := os.Open(path)
	checkTestError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	info, err := file.Stat()
	checkTestError(t, err)
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: file, Size: info.Size()}})
	checkTestError(t, err)

	pkg, err := Inspect(set)
	checkTestError(t, err)
	profile, err := BuiltinRegistry().Match(pkg)
	checkTestError(t, err)
	if profile.ID != C2150321ProfileID {
		t.Fatalf("profile = %q, want %q", profile.ID, C2150321ProfileID)
	}
	image, err := Normalize(set, pkg)
	checkTestError(t, err)
	if image.Size != 5_838_480 || image.ResetVectorAddress != 0 || image.EntryAddress != 0x1c74 || image.EntryMode != cpu.ModeARM {
		t.Fatalf("C215 image = size %d reset %#x entry %#x", image.Size, image.ResetVectorAddress, image.EntryAddress)
	}

	var original [4]byte
	_, err = image.ReadAt(original[:], image.ResetVectorAddress)
	checkTestError(t, err)
	if binary.LittleEndian.Uint32(original[:]) != pkg.ResetInstruction {
		t.Fatal("normalized reset instruction does not match inspected source")
	}
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	checkTestError(t, backend.Map(0, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	checkTestError(t, backend.WriteMemory(0, original[:]))
	result := backend.Run(context.Background(), image.ResetVectorAddress, cpu.ModeARM, 1)
	if result.Err != nil || result.Reason != cpu.StopBudget || result.Instructions != 1 || result.PC != image.EntryAddress {
		t.Fatalf("C215 first original instruction result = %+v", result)
	}
}
