package compallcd

import (
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/system"
)

// ParallelRGB444 uses byte-wide command and data ports on separate address
// strobes. The controller command set and packed pixel order are shared with
// the Compal SSD1783. The C215 initializes rows 0 through 67 and columns 0
// through 48, where each column holds two pixels.
type ParallelRGB444 struct {
	panel panel
}

func NewParallelRGB444() *ParallelRGB444 {
	d := &ParallelRGB444{}
	_ = d.Reset()
	return d
}

func (d *ParallelRGB444) Reset() error {
	d.panel = newPanel(98, 68)
	return nil
}

func (d *ParallelRGB444) Read(offset uint32, width system.Width) (uint32, error) {
	return 0, fmt.Errorf("unsupported parallel LCD read at %#x, width %d", offset, width)
}

func (d *ParallelRGB444) Write(offset uint32, width system.Width, value uint32) error {
	if width != system.Width8 || value > 0xff || (offset != 0 && offset != 2) {
		return fmt.Errorf("unsupported parallel LCD write at %#x, width %d", offset, width)
	}
	word := uint16(value)
	if offset == 2 {
		word |= 0x100
	}
	return d.panel.transfer(true, word)
}

// The handset selects inverse drive for its normally white LCD glass.
func (d *ParallelRGB444) Snapshot() *image.RGBA { return d.panel.snapshot(true) }
func (d *ParallelRGB444) PixelWrites() uint64   { return d.panel.writes }
