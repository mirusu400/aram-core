package wipi

import "math/bits"

// lineWalk steps the pixels of the Bresenham line drawLine has always drawn,
// but only the stretch of it that can fall inside a rectangle. A title that
// passes a garbage coordinate asks for a line up to 2^32 pixels long, and
// stepping all of it pixel by pixel stopped the emulator for as long as that
// took (issue #671).
//
// index counts steps from the first endpoint; it is what picks the pixels of a
// dotted line, so skipping ahead must keep it.
type lineWalk struct {
	x, y       int64
	sx, sy     int64
	dx, dy     int64 // dy is negative, as in the stepping form below.
	difference int64
	index      uint64
	last       uint64
}

// newLineWalk positions a walk at the first step whose pixel can lie within
// [minX, maxX] x [minY, maxY]. It answers false when no step can.
func newLineWalk(x1, y1, x2, y2, minX, maxX, minY, maxY int64) (lineWalk, bool) {
	walk := lineWalk{x: x1, y: y1, sx: -1, sy: -1}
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
		return lineWalk{}, false
	}
	first, last := low-start, high-start
	if step < 0 {
		first, last = start-high, start-low
	}
	if last < 0 || first > int64(major) {
		return lineWalk{}, false
	}
	if first < 0 {
		first = 0
	}
	if last > int64(major) {
		last = int64(major)
	}
	walk.index, walk.last = uint64(first), uint64(last)

	// After i steps the shorter axis has advanced floor((2*i*minor + major) /
	// (2*major)) times. The product can need more than 64 bits.
	advanced := uint64(0)
	if major != 0 {
		hi, lo := bits.Mul64(2*walk.index, minor)
		lo, carry := bits.Add64(lo, major, 0)
		advanced, _ = bits.Div64(hi+carry, lo, 2*major)
	}
	xSteps, ySteps := int64(walk.index), int64(advanced)
	if !xMajor {
		xSteps, ySteps = ySteps, xSteps
	}
	walk.x += walk.sx * xSteps
	walk.y += walk.sy * ySteps
	// The true value is small; the terms wrap and cancel in two's complement.
	walk.difference = walk.dx + walk.dy + xSteps*walk.dy + ySteps*walk.dx
	return walk, true
}

// next advances one step and answers false once the walk has passed the last
// step that can be inside the rectangle.
func (walk *lineWalk) next() bool {
	if walk.index == walk.last {
		return false
	}
	twice := walk.difference * 2
	if twice >= walk.dy {
		walk.difference += walk.dy
		walk.x += walk.sx
	}
	if twice <= walk.dx {
		walk.difference += walk.dx
		walk.y += walk.sy
	}
	walk.index++
	return true
}
