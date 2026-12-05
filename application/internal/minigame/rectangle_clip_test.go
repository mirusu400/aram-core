package minigame

import (
	"testing"
	"time"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
)

// A rectangle with a wild size draws the part inside the clip and stops; it
// must not walk every row and column outside it (issue #674).
func TestDrawRectangleVisitsOnlyTheClip(t *testing.T) {
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	if err := backend.Map(0x1000, 0x1000, cpu.PermissionRead|cpu.PermissionWrite); err != nil {
		t.Fatal(err)
	}
	runtime := &Runtime{
		cpu: backend, screenPixels: 0x1000, width: 4, height: 4,
		clipRight: 3, clipBottom: 3, drawColor: 0x00112233,
	}
	started := time.Now()
	huge := uint32(0x7fffffff)
	if err := runtime.drawRectangle([]uint32{0, 0xffff8000, 0xffff8000, huge, huge, 0}); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("a full-range rectangle took %s", elapsed)
	}
	for _, offset := range []uint32{0, 15 * 4} {
		pixel, err := runtime.readU32(0x1000 + offset)
		if err != nil {
			t.Fatal(err)
		}
		if pixel != 0x00112233 {
			t.Fatalf("pixel at offset %d = %#x, want the draw colour", offset, pixel)
		}
	}
}
