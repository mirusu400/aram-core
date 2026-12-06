// Package guestgeom decides how far the experimental widescreen setting widens
// a title's guest framebuffer. Height always stays at the title's native size;
// only the width grows, and only when a title lays its scene out from the
// runtime-reported screen size does it fill the extra columns.
package guestgeom

import "image"

// MaxEdge bounds a widened framebuffer to the same ceiling the graphics runtime
// enforces on any framebuffer edge.
const MaxEdge = 4096

// Widening is the requested widescreen geometry. Width asks for at least that
// many pixels. Aspect asks for at least the title's native height scaled by
// Aspect.X/Aspect.Y, so a 176x220 title and a 240x320 title both come out at
// the same shape instead of one fixed width. Either may be zero; the zero
// Widening keeps every title at its native size.
type Widening struct {
	Width  int
	Aspect image.Point
}

// Enabled reports whether the widening can change any title's width.
func (w Widening) Enabled() bool {
	return w.Width > 0 || validAspect(w.Aspect)
}

// Apply returns the guest width for a title whose native framebuffer is
// nativeWidth x nativeHeight: the widest of the native width, Width, and the
// aspect width for the native height, capped at MaxEdge. It never narrows a
// title, so a native screen already at least as wide keeps its width.
func (w Widening) Apply(nativeWidth, nativeHeight int) int {
	width := nativeWidth
	if w.Width > width {
		width = w.Width
	}
	if aspect := AspectWidth(nativeHeight, w.Aspect); aspect > width {
		width = aspect
	}
	if width > nativeWidth && width > MaxEdge {
		return max(nativeWidth, MaxEdge)
	}
	return width
}

// AspectWidth is the even width nearest height*aspect.X/aspect.Y, or zero when
// the aspect or height is unusable. An even width keeps a title that centres
// on width/2 on a whole pixel.
func AspectWidth(height int, aspect image.Point) int {
	if height <= 0 || !validAspect(aspect) {
		return 0
	}
	return (height*aspect.X + aspect.Y) / (2 * aspect.Y) * 2
}

func validAspect(aspect image.Point) bool {
	return aspect.X > 0 && aspect.Y > 0 && aspect.X <= MaxEdge && aspect.Y <= MaxEdge
}
