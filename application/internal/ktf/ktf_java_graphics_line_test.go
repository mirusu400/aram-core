package ktf

import (
	"image"
	"image/color"
	"testing"
	"time"
)

// referenceGraphicsLine is the line as it was drawn before the walk learned
// to skip what the clip hides: every step taken, each one tested.
func referenceGraphicsLine(state *ktfGraphics, x1, y1, x2, y2 int) {
	absolute := func(value int) int {
		if value < 0 {
			return -value
		}
		return value
	}
	dx := absolute(x2 - x1)
	stepX := -1
	if x1 < x2 {
		stepX = 1
	}
	dy := -absolute(y2 - y1)
	stepY := -1
	if y1 < y2 {
		stepY = 1
	}
	lineError := dx + dy
	for {
		point := image.Pt(x1, y1)
		if point.In(state.clip) && point.In(state.Target.Bounds()) {
			state.plot(x1, y1)
		}
		if x1 == x2 && y1 == y2 {
			return
		}
		doubleError := lineError * 2
		if doubleError >= dy {
			lineError += dy
			x1 += stepX
		}
		if doubleError <= dx {
			lineError += dx
			y1 += stepY
		}
	}
}

func lineTestGraphics(clip image.Rectangle, xor bool) *ktfGraphics {
	return &ktfGraphics{
		Target:  image.NewRGBA(image.Rect(0, 0, 8, 6)),
		clip:    clip,
		color:   color.RGBA{R: 0xff, G: 0x80, B: 0x40, A: 0xff},
		xorMode: xor,
	}
}

// Skipping the hidden part of a line must not move a single visible pixel.
// XOR paint also proves no pixel is plotted twice.
func TestDrawGraphicsLineMatchesTheUnclippedWalk(t *testing.T) {
	runtime := &Runtime{}
	clips := []image.Rectangle{
		image.Rect(0, 0, 8, 6),     // the whole target
		image.Rect(2, 1, 6, 5),     // inside it
		image.Rect(-4, -4, 3, 20),  // past its edges
		image.Rect(5, 5, 5, 5),     // empty
		image.Rect(20, 20, 30, 30), // off the target
	}
	const low, high = -7, 14
	for clipIndex, clip := range clips {
		xor := clipIndex%2 == 1
		for x1 := low; x1 <= high; x1 += 3 {
			for y1 := low; y1 <= high; y1 += 3 {
				for x2 := low; x2 <= high; x2++ {
					for y2 := low; y2 <= high; y2++ {
						want := lineTestGraphics(clip, xor)
						referenceGraphicsLine(want, x1, y1, x2, y2)
						got := lineTestGraphics(clip, xor)
						runtime.drawGraphicsLine(got, x1, y1, x2, y2)
						wantPixels := want.Target.(*image.RGBA).Pix
						gotPixels := got.Target.(*image.RGBA).Pix
						if string(wantPixels) != string(gotPixels) {
							t.Fatalf("clip %v: line (%d,%d)-(%d,%d) differs from the unclipped walk",
								clip, x1, y1, x2, y2)
						}
					}
				}
			}
		}
	}
}

// A coordinate the title never meant asks for billions of steps. Only the
// handful inside the target are worth taking (issue #685).
func TestDrawGraphicsLineWithFarEndpointsOnlyWalksTheVisiblePart(t *testing.T) {
	runtime := &Runtime{}
	state := lineTestGraphics(image.Rect(0, 0, 8, 6), false)
	started := time.Now()
	for repeat := 0; repeat < 1000; repeat++ {
		runtime.drawGraphicsLine(state, -1<<30, -1<<30, 1<<30, 1<<30)
		runtime.drawGraphicsLine(state, 1<<31-1, 3, -1<<31, 3)
		runtime.drawGraphicsLine(state, -1<<31, -1<<31, -1<<31, 1<<31-1)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("3,000 far-endpoint lines took %v", elapsed)
	}
	target := state.Target.(*image.RGBA)
	for y := 0; y < 6; y++ {
		for x := 0; x < 8; x++ {
			want := x == y || y == 3
			if got := target.RGBAAt(x, y) == state.color; got != want {
				t.Errorf("pixel (%d,%d) plotted = %v, want %v", x, y, got, want)
			}
		}
	}
}
