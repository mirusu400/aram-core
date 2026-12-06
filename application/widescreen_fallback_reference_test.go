package application

import (
	"bytes"
	"context"
	"image"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/skvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
)

// These titles fault during start-up when the widescreen setting widens them
// past the screen they were built for, and run at their own width. No table
// names them: the machine reloads them at their native width, centred in the
// requested output, before the player has pressed anything.
func TestWidenedCorpusTitlesThatFaultFallBackToNativeWidth(t *testing.T) {
	for _, test := range []struct {
		name           string
		digest         string
		widened        int
		native, height int
	}{
		{name: "엘즈웨어 KTF", digest: "444821c513acdb1452559bf43ffd53c8565cebc8c25a1364e0cbe21da2ebb866",
			widened: 568, native: 240, height: 320},
		{name: "크로이센 KTF 240x400", digest: "23919eb33365180e40a234caebc4293a97a01f48008cd3ec78c92b9c52056bb9",
			widened: 712, native: 240, height: 400},
		{name: "크로이센 LGT", digest: "a23f3c9fc2cb84e931da79898c64651a7d0d21f578343cf87ca35baa74de440e",
			widened: 568, native: 240, height: 320},
		{name: "라테일 LGT", digest: "53d8ce5a8ef077bb6216d665c64fd4d355046da6b193a3d7688b95b94e02a292",
			widened: 568, native: 240, height: 320},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, data := findAuthorizedPackage(t, test.digest)
			factory := NewFactory()
			factory.GuestAspect = image.Pt(16, 9)
			factory.FrameRunBudget = DefaultHandsetRunBudget
			factory.KTFRunBudget = DefaultKTFHandsetRunBudget
			created, err := factory.Create(context.Background(), machinecore.Source{
				Name: filepath.Base(path), ReaderAt: bytes.NewReader(data), Size: int64(len(data)),
			})
			if err != nil {
				t.Fatal(err)
			}
			machine := created.(*Machine)
			t.Cleanup(func() { _ = machine.Close() })
			if got := machine.frame.Bounds(); got != image.Rect(0, 0, test.widened, test.height) {
				t.Fatalf("guest frame = %v, want %dx%d", got, test.widened, test.height)
			}
			if err := machine.Start(context.Background()); err != nil {
				t.Fatalf("start: %v", err)
			}
			for frame := 0; frame < 120; frame++ {
				if err := machine.StepFrame(context.Background()); err != nil {
					t.Fatalf("frame %d: %v", frame, err)
				}
			}
			if machine.WidescreenFault() == "" {
				t.Fatal("the title ran widened; it no longer needs a fallback")
			}
			if got := machine.frame.Bounds(); got != image.Rect(0, 0, test.native, test.height) {
				t.Fatalf("guest frame after fallback = %v, want %dx%d", got, test.native, test.height)
			}
			if got := machine.Framebuffer().Bounds(); got != image.Rect(0, 0, test.widened, test.height) {
				t.Fatalf("output = %v, want %dx%d", got, test.widened, test.height)
			}
		})
	}
}

// 메르헨전기 (SKT) indexes a table by the canvas width while it loads. In a
// widened canvas the ArrayIndexOutOfBoundsException escapes every paint, the
// machine absorbs it as the handset would, and the title never leaves its
// loading screen. The machine builds it again at its native width instead.
func TestWidenedSKVMTitleThatThrowsFallsBackToNativeWidth(t *testing.T) {
	path, data := findAuthorizedPackage(t, "2b6d785677955bb74adb52a791d545bf4f846fcee3b53d80bbf961e1924ad227")
	factory := NewFactory()
	factory.GuestAspect = image.Pt(16, 9)
	created, err := factory.Create(context.Background(), machinecore.Source{
		Name: filepath.Base(path), ReaderAt: bytes.NewReader(data), Size: int64(len(data)),
	})
	if err != nil {
		t.Fatal(err)
	}
	machine, ok := created.(*skvmhost.Machine)
	if !ok {
		t.Fatalf("machine is %T, want *skvmhost.Machine", created)
	}
	t.Cleanup(func() { _ = machine.Close() })
	if err := machine.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	for frame := 0; frame < 300; frame++ {
		if err := machine.StepFrame(context.Background()); err != nil {
			t.Fatalf("frame %d: %v", frame, err)
		}
	}
	if fault := machine.WidescreenFault(); !strings.Contains(fault, "ArrayIndexOutOfBoundsException") {
		t.Fatalf("WidescreenFault = %q; the title ran widened and no longer needs a fallback", fault)
	}
	if count, text := machine.UncaughtGuestExceptions(); count != 0 {
		t.Fatalf("title still throws at its native width: %d %s", count, text)
	}
	if got := machine.Services().Config.Device.ScreenWidth; got != 240 {
		t.Fatalf("canvas after fallback = %d, want the native 240", got)
	}
	if got := machine.Framebuffer().Bounds(); got != image.Rect(0, 0, 568, 320) {
		t.Fatalf("output = %v, want 568x320", got)
	}
}
