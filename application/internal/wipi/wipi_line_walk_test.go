package wipi

import (
	"math/rand"
	"testing"
	"time"
)

type linePixel struct {
	x, y  int64
	index uint64
}

// referenceLine is drawLine's original loop: every pixel from one endpoint to
// the other, keeping those inside the rectangle.
func referenceLine(x1, y1, x2, y2, minX, maxX, minY, maxY int64) []linePixel {
	abs := func(value int64) int64 {
		if value < 0 {
			return -value
		}
		return value
	}
	dx := abs(x2 - x1)
	sx := int64(-1)
	if x1 < x2 {
		sx = 1
	}
	dy := -abs(y2 - y1)
	sy := int64(-1)
	if y1 < y2 {
		sy = 1
	}
	difference := dx + dy
	var pixels []linePixel
	for count := uint64(0); ; count++ {
		if x1 >= minX && x1 <= maxX && y1 >= minY && y1 <= maxY {
			pixels = append(pixels, linePixel{x1, y1, count})
		}
		if x1 == x2 && y1 == y2 {
			return pixels
		}
		twice := difference * 2
		if twice >= dy {
			difference += dy
			x1 += sx
		}
		if twice <= dx {
			difference += dx
			y1 += sy
		}
	}
}

func walkedLine(x1, y1, x2, y2, minX, maxX, minY, maxY int64) []linePixel {
	walk, visible := newLineWalk(x1, y1, x2, y2, minX, maxX, minY, maxY)
	if !visible {
		return nil
	}
	var pixels []linePixel
	for {
		if walk.x >= minX && walk.x <= maxX && walk.y >= minY && walk.y <= maxY {
			pixels = append(pixels, linePixel{walk.x, walk.y, walk.index})
		}
		if !walk.next() {
			return pixels
		}
	}
}

func sameLine(a, b []linePixel) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// The clipped walk must draw exactly the pixels, with exactly the dotted-line
// phase, that stepping the whole line drew.
func TestLineWalkMatchesFullBresenham(t *testing.T) {
	rectangles := [][4]int64{{0, 4, 0, 3}, {-2, 2, -2, 2}, {1, 1, 1, 1}, {-9, 9, -9, 9}, {3, 2, 0, 0}}
	for x1 := int64(-7); x1 <= 7; x1++ {
		for y1 := int64(-7); y1 <= 7; y1++ {
			for x2 := int64(-7); x2 <= 7; x2++ {
				for y2 := int64(-7); y2 <= 7; y2++ {
					for _, r := range rectangles {
						want := referenceLine(x1, y1, x2, y2, r[0], r[1], r[2], r[3])
						got := walkedLine(x1, y1, x2, y2, r[0], r[1], r[2], r[3])
						if !sameLine(got, want) {
							t.Fatalf("line (%d,%d)-(%d,%d) in %v: got %v, want %v", x1, y1, x2, y2, r, got, want)
						}
					}
				}
			}
		}
	}
	random := rand.New(rand.NewSource(7))
	for round := 0; round < 400; round++ {
		coordinate := func() int64 { return random.Int63n(1<<21) - 1<<20 }
		x1, y1, x2, y2 := coordinate(), coordinate(), coordinate(), coordinate()
		minX, minY := random.Int63n(600)-300, random.Int63n(600)-300
		maxX, maxY := minX+random.Int63n(320), minY+random.Int63n(320)
		want := referenceLine(x1, y1, x2, y2, minX, maxX, minY, maxY)
		got := walkedLine(x1, y1, x2, y2, minX, maxX, minY, maxY)
		if !sameLine(got, want) {
			t.Fatalf("long line (%d,%d)-(%d,%d): %d pixels, want %d", x1, y1, x2, y2, len(got), len(want))
		}
	}
}

// The longest line a title can ask for crosses the whole 32-bit range.
func TestLineWalkBoundsWorkForExtremeCoordinates(t *testing.T) {
	const low, high = int64(-1 << 31), int64(1<<31 - 1)
	started := time.Now()
	for _, line := range [][4]int64{
		{low, low, high, high}, {high, low, low, high}, {low, 5, high, 6},
		{7, low, 8, high}, {low, low, low, low}, {high, 0, low, 239},
	} {
		pixels := walkedLine(line[0], line[1], line[2], line[3], 0, 239, 0, 319)
		if len(pixels) > 240+320 {
			t.Fatalf("line %v produced %d pixels inside a 240x320 screen", line, len(pixels))
		}
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("extreme lines took %v", elapsed)
	}
	// The diagonal passes through the origin, one pixel per step.
	diagonal := walkedLine(low, low, high, high, 0, 239, 0, 319)
	if len(diagonal) != 240 || diagonal[0] != (linePixel{0, 0, 1 << 31}) || diagonal[239].y != 239 {
		t.Fatalf("diagonal = %d pixels starting %v", len(diagonal), diagonal[:1])
	}
}
