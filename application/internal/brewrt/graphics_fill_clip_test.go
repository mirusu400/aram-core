package brewrt

import (
	"testing"
	"time"
)

// A rectangle with a wild size fills the part on the surface and stops; it
// must not walk every pixel of the rest (issue #674).
func TestFillGraphicsRectVisitsOnlyTheSurface(t *testing.T) {
	r := newSyntheticRuntime(t)
	started := time.Now()
	check(t, r.fillGraphicsRect(-30000, -30000, 0x7fffffff, 0x7fffffff, 0xf800))
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("a full-range rectangle took %s", elapsed)
	}
	var pixel [2]byte
	for _, offset := range []uint32{0, (r.screenHeight-1)*r.screenWidth*2 + (r.screenWidth-1)*2} {
		check(t, r.cpu.ReadMemory(framebufferBase+offset, pixel[:]))
		if pixel != [2]byte{0x00, 0xf8} {
			t.Fatalf("pixel at offset %d = %v, want the fill colour", offset, pixel)
		}
	}
}
