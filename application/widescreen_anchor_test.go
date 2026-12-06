package application

import (
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guestgeom"
)

// leftAnchoredFrame is a width x height frame whose first native columns
// carry a gradient and whose remaining columns are fill.
func leftAnchoredFrame(width, height, native int, fill color.RGBA) *image.RGBA {
	frame := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if x < native {
				frame.SetRGBA(x, y, color.RGBA{R: uint8(10 + x), G: uint8(10 + y), B: 1, A: 0xff})
			} else {
				frame.SetRGBA(x, y, fill)
			}
		}
	}
	return frame
}

func TestMeasureLeftAnchor(t *testing.T) {
	fill := color.RGBA{A: 0xff}
	frame := leftAnchoredFrame(16, 60, 6, fill)
	layout, empty := measureLeftAnchor(frame, 6)
	if !empty || layout.strip != 0 || layout.fill != fill || layout.native != 6 {
		t.Fatalf("empty right side: layout=%+v empty=%v", layout, empty)
	}

	// A status strip across the whole top of the frame stays in place.
	for y := 0; y < 20; y++ {
		frame.SetRGBA(15, y, color.RGBA{R: 0xff, A: 0xff})
	}
	if layout, empty = measureLeftAnchor(frame, 6); !empty || layout.strip != 20 {
		t.Fatalf("top strip: layout=%+v empty=%v", layout, empty)
	}

	deep := leftAnchoredFrame(16, 60, 6, fill)
	deep.SetRGBA(10, leftAnchorStripRows, color.RGBA{G: 0xff, A: 0xff})
	if _, empty = measureLeftAnchor(deep, 6); empty {
		t.Fatal("a drawing below the top strip counted as an empty side")
	}

	drawn := leftAnchoredFrame(16, 60, 6, fill)
	drawn.SetRGBA(6, 59, color.RGBA{B: 0xff, A: 0xff})
	if _, empty = measureLeftAnchor(drawn, 6); empty {
		t.Fatal("a pixel just past the native width counted as an empty side")
	}
	if _, empty = measureLeftAnchor(frame, 16); empty {
		t.Fatal("a frame no wider than its native width was measured")
	}
}

func TestCentreLeftAnchoredKeepsStripAndPadsWithFill(t *testing.T) {
	fill := color.RGBA{R: 7, G: 8, B: 9, A: 0xff}
	frame := leftAnchoredFrame(16, 40, 6, fill)
	for x := 0; x < 16; x++ {
		frame.SetRGBA(x, 0, color.RGBA{R: uint8(100 + x), A: 0xff})
	}
	layout, empty := measureLeftAnchor(frame, 6)
	if !empty || layout.strip != 1 {
		t.Fatalf("layout=%+v empty=%v", layout, empty)
	}
	output := centreLeftAnchored(frame, layout)
	if output.Bounds() != frame.Bounds() {
		t.Fatalf("output bounds = %v", output.Bounds())
	}
	for x := 0; x < 16; x++ {
		if output.RGBAAt(x, 0) != frame.RGBAAt(x, 0) {
			t.Fatalf("strip column %d moved", x)
		}
	}
	const left = 5 // (16 - 6) / 2
	for x := 0; x < 16; x++ {
		want := fill
		if x >= left && x < left+6 {
			want = frame.RGBAAt(x-left, 30)
		}
		if got := output.RGBAAt(x, 30); got != want {
			t.Fatalf("column %d = %v, want %v", x, got, want)
		}
	}
	if !centredMatchesFrame(output, frame, layout) {
		t.Fatal("centred output does not match the frame it came from")
	}
	frame.SetRGBA(2, 30, color.RGBA{A: 0xff})
	if centredMatchesFrame(output, frame, layout) {
		t.Fatal("a changed native column still matched")
	}
}

func TestLeftAnchorHoldsBeforeCentringAgain(t *testing.T) {
	var anchor leftAnchor
	if !anchor.centred(0) {
		t.Fatal("a title that has not drawn past its native width is not centred")
	}
	anchor.observe(true, time.Second)
	if !anchor.centred(time.Second) {
		t.Fatal("an empty side moved the picture off centre")
	}
	anchor.observe(false, 2*time.Second)
	if anchor.centred(2 * time.Second) {
		t.Fatal("a frame drawn past the native width was centred")
	}
	anchor.observe(true, 3*time.Second)
	if anchor.centred(3*time.Second + leftAnchorHold - 1) {
		t.Fatal("the picture moved back before the hold")
	}
	if !anchor.centred(3*time.Second + leftAnchorHold) {
		t.Fatal("the picture stayed off centre after the hold")
	}
}

func TestPresentationCentresALeftAnchoredTitle(t *testing.T) {
	fill := color.RGBA{A: 0xff}
	machine := &Machine{
		frame:            leftAnchoredFrame(16, 40, 6, fill),
		guestWidening:    guestgeom.Widening{Aspect: image.Pt(16, 9)},
		nativeGuestWidth: 6,
	}
	output, sequence := machine.framePresentationLocked()
	rgba := output.(*image.RGBA)
	if got, want := rgba.RGBAAt(5, 10), machine.frame.RGBAAt(0, 10); got != want {
		t.Fatalf("centred column 5 = %v, want native column 0 %v", got, want)
	}
	if again, next := machine.framePresentationLocked(); again != output || next != sequence {
		t.Fatal("an unchanged left-anchored frame was republished")
	}
	if got := machine.Framebuffer().(*image.RGBA).RGBAAt(5, 10); got != machine.frame.RGBAAt(0, 10) {
		t.Fatal("Framebuffer does not show the centred picture")
	}

	// The title draws past its native width: show the frame as it is at once.
	machine.frame.SetRGBA(12, 20, color.RGBA{R: 0xff, A: 0xff})
	output, next := machine.framePresentationLocked()
	if next == sequence {
		t.Fatal("a frame drawn past the native width kept the centred picture")
	}
	if got := output.(*image.RGBA).RGBAAt(0, 10); got != machine.frame.RGBAAt(0, 10) {
		t.Fatal("a frame drawn past the native width was not shown as it is")
	}

	// Without widening the presentation never moves a frame.
	plain := &Machine{frame: leftAnchoredFrame(16, 40, 6, fill), nativeGuestWidth: 6}
	output, _ = plain.framePresentationLocked()
	if got := output.(*image.RGBA).RGBAAt(0, 10); got != plain.frame.RGBAAt(0, 10) {
		t.Fatal("a frame was centred without widescreen")
	}
}
