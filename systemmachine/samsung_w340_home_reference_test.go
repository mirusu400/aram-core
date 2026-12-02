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
			// Run both inputs from this factory-provisioned home screen.
			baseline, err := machine.SaveSnapshot()
			check(t, err)
			for _, action := range []struct {
				key    string
				area   image.Rectangle
				digest string
			}{
				// The unregistered handset draws its out-of-coverage dialog.
				{"digit-1", image.Rect(20, 140, 220, 180), "15cfc7fcf2faa4f64c5c47dc2bdaf766fd05e4bee90717eb0eda11748c44afea"},
				// The left soft key opens the nine-item main menu.
				{"soft-left", image.Rect(8, 28, 232, 244), "b2ce7e87d217fde647a38428332db2a0e6db1bbb796daba60fafef3cfff75363"},
			} {
				check(t, machine.LoadSnapshot(baseline))
				check(t, machine.SetKey(action.key, true))
				pressed := machine.Run(context.Background(), 20_000_000)
				check(t, pressed.Err)
				check(t, machine.SetKey(action.key, false))
				released := machine.Run(context.Background(), 100_000_000)
				check(t, released.Err)
				if pressed.Reason != cpu.StopBudget || released.Reason != cpu.StopBudget {
					t.Fatalf("W340 key %s stopped: %+v, %+v", action.key, pressed, released)
				}
				area := image.NewRGBA(image.Rect(0, 0, action.area.Dx(), action.area.Dy()))
				draw.Draw(area, area.Bounds(), machine.Framebuffer(), action.area.Min, draw.Src)
				if got := fmt.Sprintf("%x", sha256.Sum256(area.Pix)); got != action.digest {
					t.Fatalf("W340 panel after %s = %s, want %s", action.key, got, action.digest)
				}
			}
		} else {
			saved, err := machine.SaveMedia()
			check(t, err)
			media = &saved
		}
		check(t, machine.Close())
	}
}
