package systemmachine

import (
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/draw"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// Supply an extracted, unmodified SCH-W340 DC18 four-piece set. Each boot uses
// a new machine with only the saved NAND main and spare media from its predecessor.
func TestSamsungW340FactoryBootToIdlePrivateReference(t *testing.T) {
	directory := os.Getenv("ARAM_SAMSUNG_W340_HOME_REFERENCE")
	if directory == "" {
		t.Skip("ARAM_SAMSUNG_W340_HOME_REFERENCE is not configured")
	}
	set := openSamsungSCHReferenceSet(t, directory)
	var media *MediaState
	for stage, instructions := range []uint64{1_400_000_000, 2_400_000_000, 2_400_000_000} {
		machine, err := New(set, Options{BackendMode: CPUBackendJIT, Media: media})
		check(t, err)
		result := machine.Run(context.Background(), instructions)
		if result.Err != nil || result.Reason != cpu.StopBudget || result.Instructions != instructions {
			_ = machine.Close()
			t.Fatalf("W340 stage %d stopped: %+v", stage+1, result)
		}
		if stage == 2 {
			// The envelope/music and globe icons are drawn by the idle screen.
			// Restrict the digest to these icons so the clock and wallpaper can move.
			frame := machine.Framebuffer()
			icons := image.NewRGBA(image.Rect(0, 0, 113, 22))
			draw.Draw(icons, icons.Bounds(), frame, image.Pt(32, 0), draw.Src)
			if got := fmt.Sprintf("%x", sha256.Sum256(icons.Pix)); got != "44d8bc3a596b27681535ed850a372254fcae09e4331b9dab9a5a404208429654" {
				_ = machine.Close()
				t.Fatalf("W340 idle status icons digest = %s", got)
			}
		} else {
			saved, err := machine.SaveMedia()
			check(t, err)
			media = &saved
		}
		check(t, machine.Close())
	}
}
