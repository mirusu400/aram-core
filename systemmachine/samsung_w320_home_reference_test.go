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

func TestSamsungW320FirstRunAndKeypadPrivateReference(t *testing.T) {
	directory := os.Getenv("ARAM_SAMSUNG_W320_HOME_REFERENCE")
	if directory == "" {
		t.Skip("ARAM_SAMSUNG_W320_HOME_REFERENCE is not configured")
	}
	set := openSamsungSCHReferenceSet(t, directory)
	machine, err := New(set, Options{BackendMode: CPUBackendJIT})
	check(t, err)
	defer func() { check(t, machine.Close()) }()
	run := func(n uint64) {
		t.Helper()
		result := machine.Run(context.Background(), n)
		if result.Err != nil || result.Reason != cpu.StopBudget || result.Instructions != n {
			t.Fatalf("W320 stopped after %d of %d instructions: %+v", result.Instructions, n, result)
		}
	}
	restart := func() {
		t.Helper()
		media, err := machine.SaveMedia()
		check(t, err)
		check(t, machine.Close())
		next, err := New(set, Options{BackendMode: CPUBackendJIT, Media: &media})
		check(t, err)
		machine = next
	}
	tap := func(key string) {
		t.Helper()
		check(t, machine.SetKey(key, true))
		run(16_000_000)
		check(t, machine.SetKey(key, false))
		run(120_000_000)
	}
	panel := func(name string, area image.Rectangle, want string) {
		t.Helper()
		crop := image.NewRGBA(image.Rect(0, 0, area.Dx(), area.Dy()))
		draw.Draw(crop, crop.Bounds(), machine.Framebuffer(), area.Min, draw.Src)
		if got := fmt.Sprintf("%x", sha256.Sum256(crop.Pix)); got != want {
			t.Fatalf("W320 %s panel digest = %s, want %s", name, got, want)
		}
	}
	run(600_000_000)
	restart()
	run(2_000_000_000)
	panel("first setup question", image.Rect(31, 111, 210, 183), "5c0381f134d86f7abca816930e990d56981c2f0cf4dd4e61df65e292c33a9305")
	tap("right")
	panel("No selected", image.Rect(29, 205, 212, 247), "c7f9b4942258ea0bc0fb606d0705d6a294dc683ab36dddab9e5494031ad5db70")
	tap("ok")
	panel("repeat setup on next power-on", image.Rect(29, 104, 211, 197), "0bf037f1fd3988cdaa5b777f3a0b92f171eb9e9587e143c04de74fc6d45621b0")
	tap("right")
	tap("ok")
	run(430_000_000)
	home := func() {
		t.Helper()
		// The idle wallpaper animates behind the black NATE/OK lettering.
		// Check its shape while allowing the wallpaper colors to change.
		frame := machine.Framebuffer()
		var letters []byte
		for y := 146; y < 180; y++ {
			for x := 95; x < 145; x++ {
				r, g, b, _ := frame.At(x, y).RGBA()
				var dark byte
				if max(r, g, b) < 62*257 {
					dark = 1
				}
				letters = append(letters, dark)
			}
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(letters)); got != "fc3aebe0df84e7adf6f59f524496ecd60605f8f679384922187dea8057914751" {
			t.Fatalf("W320 NATE home lettering digest = %s", got)
		}
	}
	home()

	// The guest remembers the initial setup choices on NAND. A new machine
	// with this media goes straight to its idle screen.
	restart()
	run(2_200_000_000)
	home()
	tap("soft-left")
	panel("handset lock title", image.Rect(18, 52, 222, 89), "ea1ba3531eb472c5d3729e754fe7374f946c7e8667e3e5bcc9bdc5e4328e4d81")
	tap("digit-1")
	panel("one masked digit", image.Rect(30, 190, 210, 223), "c8de0c881d8410e339361fdd8305163ce3249e4e207deeffb18e7a2be56a688f")
}
