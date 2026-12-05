// Package linewalk steps a Bresenham line through only the part of it that
// can fall inside a rectangle.
package linewalk

import "math/bits"

// Walk steps the pixels of the Bresenham line the drawing code has always
// drawn, but only the stretch of it that can fall inside a rectangle. A title that
// passes a garbage coordinate asks for a line up to 2^32 pixels long, and
// stepping all of it pixel by pixel stopped the emulator for as long as that
// took (issue #671).
//
// Index counts steps from the first endpoint; it is what picks the pixels of a
// dotted line, so skipping ahead must keep it.
//
// Two tie-breaking rules are in use. The WIPI line steps an axis when twice
// the error reaches the other axis's distance; the GNEX line only when it
// passes it. Strict selects the second.
type Walk struct {
	X, Y       int64
	Index      uint64
	sx, sy     int64
	dx, dy     int64 // dy is negative, as in the stepping form below.
	difference int64
	last       uint64
	strict     bool
}

// New positions a walk at the first step whose pixel can lie within
// [minX, maxX] x [minY, maxY]. It answers false when no step can.
func New(x1, y1, x2, y2, minX, maxX, minY, maxY int64, strict bool) (Walk, bool) {
	walk := Walk{X: x1, Y: y1, sx: -1, sy: -1, strict: strict}
	distanceX, distanceY := x2-x1, y2-y1
	if distanceX > 0 {
		walk.sx = 1
	} else {
		distanceX = -distanceX
	}
	if distanceY > 0 {
		walk.sy = 1
	} else {
		distanceY = -distanceY
	}
	walk.dx, walk.dy = distanceX, -distanceY

	// The longer axis advances on every step, so the steps whose pixel is
	// inside the rectangle along that axis form one interval.
	major, minor := uint64(distanceX), uint64(distanceY)
	start, step, low, high := x1, walk.sx, minX, maxX
	xMajor := distanceX >= distanceY
	if !xMajor {
		major, minor = minor, major
		start, step, low, high = y1, walk.sy, minY, maxY
	}
	if low > high {
		return Walk{}, false
	}
	first, last := low-start, high-start
	if step < 0 {
		first, last = start-high, start-low
	}
	if last < 0 || first > int64(major) {
		return Walk{}, false
	}
	if first < 0 {
		first = 0
	}
	if last > int64(major) {
		last = int64(major)
	}
	walk.Index, walk.last = uint64(first), uint64(last)

	// After i steps the shorter axis has advanced floor((2*i*minor + major) /
	// (2*major)) times, or one fewer when that division is exact and the rule
	// is strict. The product can need more than 64 bits.
	advanced := uint64(0)
	if major != 0 {
		bias := major
		if strict {
			bias--
		}
		hi, lo := bits.Mul64(2*walk.Index, minor)
		lo, carry := bits.Add64(lo, bias, 0)
		advanced, _ = bits.Div64(hi+carry, lo, 2*major)
	}
	xSteps, ySteps := int64(walk.Index), int64(advanced)
	if !xMajor {
		xSteps, ySteps = ySteps, xSteps
	}
	walk.X += walk.sx * xSteps
	walk.Y += walk.sy * ySteps
	// The true value is small; the terms wrap and cancel in two's complement.
	walk.difference = walk.dx + walk.dy + xSteps*walk.dy + ySteps*walk.dx
	return walk, true
}

// Next advances one step and answers false once the walk has passed the last
// step that can be inside the rectangle.
func (walk *Walk) Next() bool {
	if walk.Index == walk.last {
		return false
	}
	twice := walk.difference * 2
	stepX, stepY := twice >= walk.dy, twice <= walk.dx
	if walk.strict {
		stepX, stepY = twice > walk.dy, twice < walk.dx
	}
	if stepX {
		walk.difference += walk.dy
		walk.X += walk.sx
	}
	if stepY {
		walk.difference += walk.dx
		walk.Y += walk.sy
	}
	walk.Index++
	return true
}
