package application

import (
	"bytes"
	"crypto/sha256"
	"image"
	"image/color"
	"image/draw"

	"github.com/mirusu400/aram-core/application/internal/quirkdb"
	machinecore "github.com/mirusu400/aram-core/core"
)

// framePresentationCache holds the last frame handed to a driver so an
// unchanged screen can be republished instead of copied again.
type framePresentationCache struct {
	image    *image.RGBA
	sequence uint64
	hash     [sha256.Size]byte
	// hashed marks the cached frame as one identified by the graphics
	// service's presentation hash rather than by comparing pixels.
	hashed bool
	// blank marks the placeholder shown before a runtime has presented
	// anything, so it is not rebuilt on every tick either.
	blank bool
	// centred marks a frame shown with its native columns centred because the
	// title left the rest of a widened frame alone; layout says how.
	centred bool
	layout  leftAnchorLayout
}

// FramePresentation returns the current guest frame together with a sequence
// that changes only when the pixels change.
//
// A driver polls the framebuffer once per host tick, whether or not the guest
// drew anything, so Framebuffer's unconditional allocate-and-copy was charged
// to every tick of every title. This reports the same pixels while letting the
// caller skip the work when the sequence is unchanged.
//
// The returned image is immutable and is shared between calls: a caller that
// needs to own or mutate the pixels must use Framebuffer, which always copies.
func (m *Machine) FramePresentation() (image.Image, uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.framePresentationLocked()
}

// VideoPresentation anchors the immutable frame to the same deterministic
// guest timeline and discontinuity generation as published audio.
func (m *Machine) VideoPresentation() machinecore.VideoPresentation {
	m.mu.Lock()
	defer m.mu.Unlock()
	frame, sequence := m.framePresentationLocked()
	return machinecore.VideoPresentation{
		Image:      frame,
		Sequence:   sequence,
		GuestNS:    int64(m.guestTimeLocked()),
		Generation: m.audioGenerationValue(),
	}
}

// framePresentationLocked is the shared legacy/timestamped presentation path.
// Callers hold m.mu.
func (m *Machine) framePresentationLocked() (image.Image, uint64) {
	if m.ktf != nil && m.ktf.Services != nil {
		sequence, hash := m.ktf.Services.Graphics.LastFramePresentation()
		if sequence == 0 {
			return m.publishBlankFrame()
		}
		if m.presentation.image != nil &&
			m.presentation.hashed &&
			m.presentation.hash == hash &&
			!m.anchorModeChangedLocked(m.frame.Bounds().Dx()) {
			return m.presentation.image, m.presentation.sequence
		}
		// KTF Java paint callbacks draw cooperatively across several host
		// quanta, so only the graphics service's committed frame may be shown.
		presented := m.ktf.Services.Graphics.LastFrameImage()
		if presented == nil {
			return m.publishBlankFrame()
		}
		output := m.anchoredFrameLocked(presented)
		if output == nil {
			output = m.presentGuestFrame(presented)
		}
		return m.publishFrame(output, hash, true, false)
	}
	if m.presentation.image != nil &&
		!m.presentation.hashed &&
		!m.presentation.blank &&
		m.presentationMatchesFrame(m.presentation.image) &&
		!m.anchorModeChangedLocked(m.frame.Bounds().Dx()) {
		return m.presentation.image, m.presentation.sequence
	}
	output := m.anchoredFrameLocked(m.frame)
	if output == nil {
		output = m.snapshotGuestFrame()
	}
	return m.publishFrame(output, [sha256.Size]byte{}, false, false)
}

// anchoredCopyLocked returns frame centred the way the presentation currently
// shows it, or nil when it is shown as it is. Unlike anchoredFrameLocked it
// records nothing. Callers hold m.mu.
func (m *Machine) anchoredCopyLocked(frame *image.RGBA) *image.RGBA {
	native := m.leftAnchorNativeLocked(frame.Bounds().Dx())
	if native == 0 || m.leftAnchor.whole {
		return nil
	}
	layout, empty := measureLeftAnchor(frame, native)
	if !empty {
		return nil
	}
	return centreLeftAnchored(frame, layout)
}

// snapshotGuestFrame copies the guest framebuffer into a new output image,
// centred in the presentation width when a widescreen limit narrowed the
// guest. Callers hold m.mu.
func (m *Machine) snapshotGuestFrame() *image.RGBA {
	if centred := m.anchoredCopyLocked(m.frame); centred != nil {
		return centred
	}
	if m.presentationWidth > m.frame.Bounds().Dx() {
		return m.presentGuestFrame(m.frame)
	}
	snapshot := image.NewRGBA(m.frame.Bounds())
	copy(snapshot.Pix, m.frame.Pix)
	return snapshot
}

// presentationMatchesFrame reports whether output already shows the current
// guest framebuffer, so an unchanged screen is republished instead of copied.
// Callers hold m.mu.
func (m *Machine) presentationMatchesFrame(output *image.RGBA) bool {
	if m.presentation.centred {
		return centredMatchesFrame(output, m.frame, m.presentation.layout)
	}
	bounds := m.frame.Bounds()
	if m.presentationWidth <= bounds.Dx() {
		return output.Bounds() == bounds && bytes.Equal(output.Pix, m.frame.Pix)
	}
	if output.Bounds() != m.presentationBounds() {
		return false
	}
	left := (m.presentationWidth - bounds.Dx()) / 2
	rowBytes := bounds.Dx() * 4
	for y := 0; y < bounds.Dy(); y++ {
		start := y*output.Stride + left*4
		guest := y * m.frame.Stride
		if !bytes.Equal(output.Pix[start:start+rowBytes], m.frame.Pix[guest:guest+rowBytes]) {
			return false
		}
	}
	return true
}

// publishBlankFrame shows the placeholder used before a runtime commits its
// first frame. Callers hold m.mu.
func (m *Machine) publishBlankFrame() (image.Image, uint64) {
	if m.presentation.image != nil &&
		m.presentation.blank &&
		m.presentation.image.Bounds() == m.presentationBounds() {
		return m.presentation.image, m.presentation.sequence
	}
	blank := image.NewRGBA(m.presentationBounds())
	draw.Draw(
		blank,
		blank.Bounds(),
		image.NewUniform(color.Black),
		image.Point{},
		draw.Src,
	)
	m.presentation.centred = false
	return m.publishFrame(blank, [sha256.Size]byte{}, false, true)
}

// Some titles must keep a narrower guest geometry even when the host asks for
// a wider output. Center the committed guest frame in that requested canvas.
func (m *Machine) presentationBounds() image.Rectangle {
	bounds := m.frame.Bounds()
	if m.presentationWidth > bounds.Dx() {
		return image.Rect(0, 0, m.presentationWidth, bounds.Dy())
	}
	return bounds
}

// widenedGuestWidth sizes a title's guest framebuffer for the experimental
// widescreen request and records the native and output widths. A title with a
// known widescreen limit keeps a narrower guest frame, and one that faulted in
// a widened frame keeps its native width; either is presented centred in the
// requested width. Every other title gets the requested width directly.
func (m *Machine) widenedGuestWidth(
	packageSHA256, imageSHA256 string,
	nativeWidth, nativeHeight int,
) int {
	m.presentationWidth = 0
	m.nativeGuestWidth = nativeWidth
	requested := m.guestWidening.Apply(nativeWidth, nativeHeight)
	guest := requested
	if limit, limited := quirkdb.WidescreenMaxWidth(packageSHA256, imageSHA256); limited {
		guest = min(guest, max(nativeWidth, limit))
	}
	if m.widthFallback.fault != "" {
		guest = nativeWidth
	}
	if guest < requested {
		m.presentationWidth = requested
	}
	return guest
}

// presentGuestFrame centres a guest frame in the presentation width. It returns
// guest itself when no widescreen limit narrowed the guest.
func (m *Machine) presentGuestFrame(guest *image.RGBA) *image.RGBA {
	if guest == nil || m.presentationWidth <= guest.Bounds().Dx() {
		return guest
	}
	output := image.NewRGBA(image.Rect(0, 0, m.presentationWidth, guest.Bounds().Dy()))
	draw.Draw(output, output.Bounds(), image.NewUniform(color.Black), image.Point{}, draw.Src)
	left := (m.presentationWidth - guest.Bounds().Dx()) / 2
	draw.Draw(output, guest.Bounds().Add(image.Pt(left, 0)), guest, guest.Bounds().Min, draw.Src)
	return output
}

// publishFrame adopts a newly materialized frame and advances the sequence.
// Callers hold m.mu.
func (m *Machine) publishFrame(
	frame *image.RGBA,
	hash [sha256.Size]byte,
	hashed bool,
	blank bool,
) (image.Image, uint64) {
	m.presentation.image = frame
	m.presentation.hash = hash
	m.presentation.hashed = hashed
	m.presentation.blank = blank
	m.presentation.sequence++
	return m.presentation.image, m.presentation.sequence
}
