package f3

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

const epaperSPIBase uint32 = 0x09e00000

// The F3 panel is attached to LoCosto MSSPI device 0. The ROM programs SET1,
// SET2 and CTRL at 0x061c9d0c. The transmit routines at 0x061c9d72 and
// 0x061c9d92 start a 32-bit transfer, then poll WE_ST and, on reads, RE_ST.
type epaperSPI struct {
	setup1, setup2, control uint32
	status, tx, rx          uint32
	panel                   epaperPanel
}

func mapEPaperSPI(bus *system.Bus) (*epaperSPI, error) {
	d := new(epaperSPI)
	if err := bus.MapMMIO("f3-epaper-spi", epaperSPIBase+0x24, 0x18, d); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *epaperSPI) Reset() error {
	// E Ink retains its optical state across a controller reset.
	shown, refreshes := d.panel.shown, d.panel.refreshes
	*d = epaperSPI{}
	d.panel.shown, d.panel.refreshes = shown, refreshes
	return nil
}

func (d *epaperSPI) Read(off uint32, width system.Width) (uint32, error) {
	if width != system.Width32 {
		return 0, fmt.Errorf("F3 MSSPI read width %d at %#x", width, off+0x24)
	}
	switch off + 0x24 {
	case 0x24:
		return d.setup1, nil
	case 0x28:
		return d.setup2, nil
	case 0x2c:
		return d.control, nil
	case 0x30:
		return d.status, nil
	case 0x38:
		d.status &^= 1
		return d.rx, nil
	default:
		return 0, fmt.Errorf("unsupported F3 MSSPI read at %#x", off+0x24)
	}
}

func (d *epaperSPI) Write(off uint32, width system.Width, value uint32) error {
	if width != system.Width32 {
		return fmt.Errorf("F3 MSSPI write width %d at %#x", width, off+0x24)
	}
	switch off + 0x24 {
	case 0x24:
		d.setup1 = value
	case 0x28:
		d.setup2 = value
	case 0x34:
		d.tx = value
		d.status &^= 2
	case 0x2c:
		d.control = value &^ 3
		action := value & 3
		if action == 0 {
			return nil
		}
		if d.setup1&1 == 0 || d.setup2&0x8000 == 0 || d.control&0x3fc != 0x7c || action == 3 {
			return fmt.Errorf("unsupported F3 MSSPI transfer SET1=%#x SET2=%#x CTRL=%#x", d.setup1, d.setup2, value)
		}
		if action == 1 {
			rx, err := d.panel.read(d.tx)
			if err != nil {
				return err
			}
			d.rx, d.status = rx, 3
		} else {
			d.panel.write(d.tx)
			d.status = 2
		}
	default:
		return fmt.Errorf("unsupported F3 MSSPI write at %#x", off+0x24)
	}
	return nil
}

// SSD1621 shadow RAM holds 8 banks of 24 independently addressable outputs.
// The physical electrodes move only on a refresh. The original firmware sends
// all eight banks at 0x0611ba12 followed by the partial waveform at 0x0611ba20.
// The panel's wiring and the full waveform were also measured on a handset:
// https://wiki.steve-m.de/epaper_display
type epaperPanel struct {
	pending, shown [8]uint32
	written        uint8
	refreshes      uint64
}

func (p *epaperPanel) write(word uint32) {
	if word == 0x80400000 || word == 0x80800000 {
		// The optical power-on state is unknown until firmware supplies all
		// banks. Subsequent refreshes may update only part of the screen.
		if p.written == 0xff {
			p.shown = p.pending
			p.refreshes++
		}
		return
	}
	addr := byte(word >> 24)
	switch addr {
	case 0xa0, 0xa2, 0xa4, 0xa6, 0xe0, 0xe2, 0xe4, 0xe6:
		bank := (addr>>4)&4 | (addr>>1)&3
		p.pending[bank] = word & 0x00ffffff
		p.written |= 1 << bank
	}
}

func (p *epaperPanel) read(word uint32) (uint32, error) {
	switch word {
	case 0x16000000:
		// The ROM polls bit 15 while a waveform is in progress. Optical
		// updates complete synchronously in this model.
		return 0, nil
	case 0x56000000:
		// At 0x0611bab8 the ROM decodes degrees Celsius from bits [25:18].
		// Use room temperature for a board without an external sensor input.
		const temperature = 25
		return temperature << 18, nil
	default:
		return 0, fmt.Errorf("unsupported SSD1621 read %#08x", word)
	}
}
