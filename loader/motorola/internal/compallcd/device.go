// Package compallcd models the Calypso uWire LCD connection on Compal E86 and E99.
package compallcd

import (
	"fmt"
	"image"
	"image/color"

	"github.com/mirusu400/aram-core/system"
)

const (
	Base uint32 = 0xfffe4000
	Size uint32 = 10

	csCommand = 1 << 12
	start     = 1 << 13
)

// Device is the uWire master and the panel on chip select 0. A serial write
// finishes within its MMIO transaction. No guest clock cycles or IRQs are modeled.
type Device struct {
	model string
	regs  [5]uint16
	panel panel
}

func New(model string) (*Device, error) {
	if model != "C139" && model != "C155" {
		return nil, fmt.Errorf("unknown Compal LCD model %q", model)
	}
	d := &Device{model: model}
	return d, d.Reset()
}

func (d *Device) Reset() error {
	d.regs = [5]uint16{}
	width, height := 96, 64
	if d.model == "C155" {
		width, height = 98, 67
	}
	d.panel = newPanel(width, height)
	return nil
}

func newPanel(width, height int) panel {
	return panel{
		gram:   image.NewRGBA(image.Rect(0, 0, width, height)),
		colors: make(map[color.RGBA]int),
		x1:     width - 1, y1: height - 1,
	}
}

func (d *Device) Read(offset uint32, width system.Width) (uint32, error) {
	if width != system.Width16 || offset >= Size || offset%2 != 0 {
		return 0, fmt.Errorf("invalid uWire read at %#x, width %d", offset, width)
	}
	return uint32(d.regs[offset/2]), nil
}

func (d *Device) Write(offset uint32, width system.Width, value uint32) error {
	if width != system.Width16 || offset >= Size || offset%2 != 0 {
		return fmt.Errorf("invalid uWire write at %#x, width %d", offset, width)
	}
	v := uint16(value)
	if offset == 2 {
		// Original firmware asserts CS and START together. The master also
		// supports a separate chip-select write followed by a transfer.
		if v&start != 0 {
			if d.regs[4]&1 == 0 || (v|d.regs[1])&csCommand == 0 || v>>10&3 != 0 || v&0x3ff != 9<<5 {
				return fmt.Errorf("unsupported uWire LCD transfer %#x", v)
			}
			word := d.regs[0] >> 7 // nine bits aligned to bit 15 of DATA
			if err := d.panel.transfer(d.model == "C155", word); err != nil {
				return err
			}
		}
		// START is a strobe. CSRB and RDRB are read-only status bits.
		v &= 0x1fff
	}
	d.regs[offset/2] = v
	return nil
}

// Snapshot copies visible GRAM. Unwritten pixels are transparent. A disabled
// panel or a panel with no guest-written pixels has no snapshot.
func (d *Device) Snapshot() *image.RGBA {
	return d.panel.snapshot(false)
}

func (p *panel) snapshot(reversePolarity bool) *image.RGBA {
	if !p.on || p.sleep || p.writes == 0 {
		return nil
	}
	got := image.NewRGBA(p.gram.Rect)
	copy(got.Pix, p.gram.Pix)
	if p.inverse != reversePolarity {
		for i := 0; i < len(got.Pix); i += 4 {
			if got.Pix[i+3] != 0 {
				got.Pix[i] ^= 0xff
				got.Pix[i+1] ^= 0xff
				got.Pix[i+2] ^= 0xff
			}
		}
	}
	return got
}

func (d *Device) PixelWrites() uint64 { return d.panel.writes }

// HasContent reports a fully written, nonuniform, enabled surface at the end
// of a window transfer. It does not identify UI content or the OS boot phase.
func (d *Device) HasContent() bool {
	p := &d.panel
	return p.on && !p.sleep && p.complete && p.covered == p.gram.Rect.Dx()*p.gram.Rect.Dy() && len(p.colors) > 1
}
