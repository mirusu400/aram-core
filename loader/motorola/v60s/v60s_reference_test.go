package v60s

import (
	"context"
	"encoding/binary"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
)

// TestV60S020F05PrivateReference is opt-in and never logs or persists its path
// or bytes. The environment variable must point directly to the authorized
// exact flat JTAG image.
func TestV60S020F05PrivateReference(t *testing.T) {
	path := os.Getenv("ARAM_MOTOROLA_V60S_REFERENCE")
	if path == "" {
		t.Skip("ARAM_MOTOROLA_V60S_REFERENCE is not configured")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal("open configured V60s reference:", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	info, err := file.Stat()
	if err != nil {
		t.Fatal("stat configured V60s reference:", err)
	}
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: file, Size: info.Size()}})
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := BuiltinRegistry().Match(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if profile.ID != V60S020F05ProfileID || profile.Manufacturer != "Motorola" ||
		profile.Model != "V60s" || profile.Build != "8610_02.0F.05" {
		t.Fatalf("unexpected exact profile identity: %+v", profile)
	}
	image, err := Normalize(set, pkg, profile)
	if err != nil {
		t.Fatal(err)
	}
	if image.Size() != 8<<20 || image.MappingAddress() != 0 ||
		image.ResetAddress() != 0 || image.ResetTarget() != 0x124 {
		t.Fatalf("unexpected V60s mapping: size=%#x mapping=%#x reset=%#x target=%#x",
			image.Size(), image.MappingAddress(), image.ResetAddress(), image.ResetTarget())
	}
	var sourceReset [4]byte
	if _, err := image.ReadAt(sourceReset[:], 0); err != nil {
		t.Fatal(err)
	}

	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	result, err := image.ExecuteResetInstruction(context.Background(), backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != cpu.StopBudget || result.Instructions != 1 || result.PC != 0x124 {
		t.Fatalf("reset execution = %+v", result)
	}
	firstCode := backend.Run(context.Background(), result.PC, cpu.ModeARM, 1)
	if firstCode.Err != nil || firstCode.Reason != cpu.StopBudget ||
		firstCode.Instructions != 1 || firstCode.PC != 0x128 {
		t.Fatalf("first reset-target instruction = %+v", firstCode)
	}
	var loadedReset [4]byte
	if err := backend.ReadMemory(0, loadedReset[:]); err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(loadedReset[:]) != binary.LittleEndian.Uint32(sourceReset[:]) {
		t.Fatal("loaded reset instruction differs from exact source")
	}
}
