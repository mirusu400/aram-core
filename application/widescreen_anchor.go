package application

import (
	"bytes"
	"image"
	"image/color"
	"time"
)

// A title that ignores the screen size it is given lays its whole screen out
// in the columns of the handset it was built for and leaves the rest of a
// widened frame alone, so its picture hugs the left edge of the output. A list
// of such titles by image hash misses every patched or rebuilt copy, so the
// presentation watches what a title draws instead. While every column past the
// native width holds one colour, the output shows the native columns in its
// middle, padded with that colour. The guest keeps drawing into its widened
// frame; only the presentation moves.
//
// A frame that draws past the native width is shown whole at once. The
// picture moves back to the middle only after the columns past the native width
// have held one colour for leftAnchorHold of guest time, so a scene that
// leaves that side empty for a moment does not make it jump.
const leftAnchorHold = 5 * time.Second

// leftAnchorStripRows is the deepest band of rows at the top of a frame that
// may still be drawn past the native width while everything below is empty.
// The KTF annunciator a title asks the handset to show spans the whole frame
// width; such a band is shown in place, the rest is centred under it.
const leftAnchorStripRows = 24

// leftAnchor is the presentation's view of whether the title leaves the
// columns past its native width alone. The zero value centres: a title that
// never draws past its native width is centred from its first frame.
type leftAnchor struct {
	// whole means the output shows the frame as it is.
	whole bool
	// drawnPast means the last measured frame drew past the native width.
	drawnPast bool
	// emptySince is the guest time since which measured frames have left the
	// columns past the native width alone.
	emptySince time.Duration
}

// observe records one newly presented frame's measurement.
func (a *leftAnchor) observe(empty bool, now time.Duration) {
	if !empty {
		a.drawnPast = true
		a.whole = true
		return
	}
	if a.drawnPast {
		a.drawnPast = false
		a.emptySince = now
	}
}

// centred reports whether the output centres the native columns at now.
func (a *leftAnchor) centred(now time.Duration) bool {
	if a.whole && !a.drawnPast && now-a.emptySince >= leftAnchorHold {
		a.whole = false
	}
	return !a.whole
}

// leftAnchorLayout describes how one frame is centred.
type leftAnchorLayout struct {
	native int
	strip  int
	fill   color.RGBA
}

// measureLeftAnchor reports whether frame leaves every column from native on
// in one colour, below a top band of at most leftAnchorStripRows rows. The
// layout names the band and the colour.
func measureLeftAnchor(frame *image.RGBA, native int) (leftAnchorLayout, bool) {
	bounds := frame.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if native <= 0 || native >= width || height <= 0 {
		return leftAnchorLayout{}, false
	}
	bottom := frame.PixOffset(bounds.Min.X+native, bounds.Max.Y-1)
	fill := color.RGBA{
		R: frame.Pix[bottom], G: frame.Pix[bottom+1],
		B: frame.Pix[bottom+2], A: frame.Pix[bottom+3],
	}
	empty := fillRow(width-native, fill)
	for y := height - 1; y >= 0; y-- {
		start := frame.PixOffset(bounds.Min.X+native, bounds.Min.Y+y)
		if bytes.Equal(frame.Pix[start:start+len(empty)], empty) {
			continue
		}
		strip := y + 1
		if strip > leftAnchorStripRows || strip*2 > height {
			return leftAnchorLayout{}, false
		}
		return leftAnchorLayout{native: native, strip: strip, fill: fill}, true
	}
	return leftAnchorLayout{native: native, fill: fill}, true
}

// centreLeftAnchored returns a frame-sized output with the top band copied in
// place and, below it, the native columns centred in the fill colour.
func centreLeftAnchored(frame *image.RGBA, layout leftAnchorLayout) *image.RGBA {
	bounds := frame.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	output := image.NewRGBA(image.Rect(0, 0, width, height))
	left := (width - layout.native) / 2
	background := fillRow(width, layout.fill)
	for y := 0; y < height; y++ {
		row := output.Pix[y*output.Stride : y*output.Stride+width*4]
		source := frame.PixOffset(bounds.Min.X, bounds.Min.Y+y)
		if y < layout.strip {
			copy(row, frame.Pix[source:source+width*4])
			continue
		}
		copy(row, background)
		copy(row[left*4:(left+layout.native)*4], frame.Pix[source:source+layout.native*4])
	}
	return output
}

// centredMatchesFrame reports whether output is frame centred by layout.
func centredMatchesFrame(output, frame *image.RGBA, layout leftAnchorLayout) bool {
	bounds := frame.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if output.Bounds() != image.Rect(0, 0, width, height) {
		return false
	}
	left := (width - layout.native) / 2
	empty := fillRow(width-layout.native, layout.fill)
	for y := 0; y < height; y++ {
		row := output.Pix[y*output.Stride : y*output.Stride+width*4]
		source := frame.Pix[frame.PixOffset(bounds.Min.X, bounds.Min.Y+y):]
		if y < layout.strip {
			if !bytes.Equal(row, source[:width*4]) {
				return false
			}
			continue
		}
		if !bytes.Equal(row[left*4:(left+layout.native)*4], source[:layout.native*4]) ||
			!bytes.Equal(source[layout.native*4:width*4], empty) {
			return false
		}
	}
	return true
}

func fillRow(pixels int, fill color.RGBA) []byte {
	row := make([]byte, pixels*4)
	for i := 0; i < len(row); i += 4 {
		row[i], row[i+1], row[i+2], row[i+3] = fill.R, fill.G, fill.B, fill.A
	}
	return row
}

// leftAnchorNativeLocked is the native width the presentation measures
// against, or 0 when it shows frames as they are. Callers hold m.mu.
func (m *Machine) leftAnchorNativeLocked(frameWidth int) int {
	if !m.guestWidening.Enabled() || m.nativeGuestWidth <= 0 ||
		m.nativeGuestWidth >= frameWidth || m.presentationWidth > frameWidth {
		return 0
	}
	return m.nativeGuestWidth
}

// anchoredFrameLocked returns the output for a newly presented guest frame and
// records whether it is centred. Callers hold m.mu.
func (m *Machine) anchoredFrameLocked(frame *image.RGBA) *image.RGBA {
	m.presentation.centred = false
	native := m.leftAnchorNativeLocked(frame.Bounds().Dx())
	if native == 0 {
		return nil
	}
	now := m.guestTimeLocked()
	layout, empty := measureLeftAnchor(frame, native)
	m.leftAnchor.observe(empty, now)
	if !empty || !m.leftAnchor.centred(now) {
		return nil
	}
	m.presentation.centred = true
	m.presentation.layout = layout
	return centreLeftAnchored(frame, layout)
}

// anchorModeChangedLocked reports whether an unchanged frame must be
// presented again because the hold has moved it back to the middle. Callers
// hold m.mu.
func (m *Machine) anchorModeChangedLocked(frameWidth int) bool {
	if m.leftAnchorNativeLocked(frameWidth) == 0 {
		return m.presentation.centred
	}
	return m.leftAnchor.centred(m.guestTimeLocked()) != m.presentation.centred
}
