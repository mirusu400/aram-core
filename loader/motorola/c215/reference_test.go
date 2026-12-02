package c215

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

	ctx := context.Background()
	board, err := NewBoard(ctx, set, EmulatedRevision)
	checkTestError(t, err)
	t.Cleanup(func() { _ = board.Close() })
	run := func(ticks uint64) {
		t.Helper()
		trace, err := board.Run(ctx, ticks)
		checkTestError(t, err)
		if trace.CPU.Err != nil || trace.CPU.Reason != cpu.StopBudget || trace.CPU.Instructions != ticks {
			t.Fatalf("C215 board stopped at %#x after %d instructions: %v", trace.CPU.PC, trace.CPU.Instructions, trace.CPU.Err)
		}
	}
	checkScreen := func(want string) {
		t.Helper()
		screen := board.Screen()
		if screen == nil || screen.Rect.Dx() != 98 || screen.Rect.Dy() != 68 {
			t.Fatal("C215 LCD frame missing")
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(screen.Pix)); got != want {
			t.Fatalf("guest LCD SHA-256 = %s, want %s", got, want)
		}
	}
	tap := func(key string) {
		t.Helper()
		checkTestError(t, board.SetKey(key, true))
		run(5_000_000)
		checkTestError(t, board.SetKey(key, false))
		run(10_000_000)
	}
	run(220_000_000)
	checkScreen("ccaa0e9a98d1fdf856d3d66d8482e5b3a43d8b362911038882cb700bdc0899cc") // Searching for Network
	tap("end")
	checkScreen("0b816ce7e83a91025345b064675618f6fe22f6051d019dc2c8d2799c86edb08a") // Hello, PH.BOOK, CALLS
	for _, key := range []string{"digit-1", "digit-2", "digit-3"} {
		tap(key)
	}
	checkScreen("6f7bb63da568e7fa2e9714f63d75f813861a5b3464f4194f9ee4bd25e23907f9") // 123, DELETE, STORE
}
