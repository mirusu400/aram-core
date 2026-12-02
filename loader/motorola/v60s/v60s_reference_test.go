package v60s

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
)

func privateReference(t *testing.T) firmwareset.Set {
	t.Helper()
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
	return set
}

// TestV60S020F05PrivateReference is opt-in and never logs or persists its path
// or bytes. The environment variable must point directly to the authorized
// exact flat JTAG image.
func TestV60S020F05PrivateReference(t *testing.T) {
	set := privateReference(t)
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

func TestPrivateV60sHomeMenuAndDial(t *testing.T) {
	ctx := context.Background()
	b, err := NewBoard(ctx, privateReference(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	run := func(budget uint64) {
		t.Helper()
		r, err := b.Run(ctx, budget)
		if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.Elapsed != budget {
			t.Fatalf("V60s run for %d: %+v, %v", budget, r, err)
		}
	}
	checkFrame := func(stage, want string) {
		t.Helper()
		if got := fmt.Sprintf("%x", sha256.Sum256(b.Screen().Pix)); got != want {
			t.Fatalf("%s frame %s, want %s", stage, got, want)
		}
	}
	tap := func(key string) {
		t.Helper()
		if err := b.SetKey(key, true); err != nil {
			t.Fatal(err)
		}
		run(7_000_000)
		if err := b.SetKey(key, false); err != nil {
			t.Fatal(err)
		}
		run(8_000_000)
	}
	const home = "d02f211074a317c05e4d67a74f9f8563104c552a8177e4293ce8d9b162862946"
	run(180_000_000)
	checkFrame("home", home)
	tap("menu")
	checkFrame("phonebook menu", "901a5d4b3090e72c82d26b6aa569edf1e6ea2b55e9ff8d330d5295b3bc6d5902")
	tap("soft-left")
	checkFrame("exit to home", home)
	tap("digit-1")
	checkFrame("dial 1", "2c07516cfa8e548bb6091cb2a8cfeda146455dd95c88b404ca59427e2187ef4e")
	saved, err := b.SaveMedia()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.PowerCycle(ctx, saved); err != nil {
		t.Fatal(err)
	}
	run(180_000_000)
	checkFrame("restored NOR home", home)
}
