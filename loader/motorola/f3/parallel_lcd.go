package f3

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// LoCosto parallel LCD interface (SWPU092J ch. 21, tables 21-7..21-12).
// The F3's segmented EPD has its own SPI bus. This transmitter drives the
// parallel port, without sending these words to the segmented display.
type parallelLCD struct {
	wait          *system.CPUHaltLine
	pending       bool
	pendingWord   uint16
	control, pins uint16
	fifo          [128]uint16
	head, count   int
	phase         uint64
	secondByte    bool
	dataPins      byte
}

func (p *parallelLCD) Reset() error {
	*p = parallelLCD{wait: p.wait, control: 0x3801, pins: 0xfff1}
	return nil
}

func (p *parallelLCD) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 0:
		return uint32(p.control), nil
	case 2:
		return uint32(p.pins), nil
	case 4:
		status := uint32(0xfff8)
		if p.count == 0 {
			status |= 1
		}
		if p.count == len(p.fifo) {
			status |= 2
		}
		return status, nil
	}
	return 0, fmt.Errorf("unsupported parallel LCD read at %#x", off)
}

func (p *parallelLCD) Write(off uint32, w system.Width, v uint32) error {
	if w != system.Width16 {
		return system.ErrInvalidWidth
	}
	switch off {
	case 0:
		if v&1 == 0 {
			return p.Reset()
		}
		if v&0x1c0 != 0 {
			return fmt.Errorf("unsupported parallel LCD DMA/interrupt configuration %#x", v)
		}
		if (p.control^uint16(v))&0xc != 0 {
			p.phase = 0 // restart the TX divider when its divisor changes
		}
		p.control = uint16(v)
	case 2:
		if v&4 != 0 {
			return fmt.Errorf("parallel LCD read cycle requires external controller data")
		}
		p.pins = uint16(v) | 0xffc0
	case 6:
		if p.count == len(p.fifo) {
			if p.wait == nil || p.pending {
				return fmt.Errorf("parallel LCD bus is waiting for FIFO space")
			}
			p.pending = true
			p.pendingWord = uint16(v)
			p.wait.WaitForBus(p.waitTicks)
			return nil
		}
		p.fifo[(p.head+p.count)%len(p.fifo)] = uint16(v)
		p.count++
	default:
		return fmt.Errorf("unsupported parallel LCD write at %#x", off)
	}
	return nil
}

func (p *parallelLCD) waitTicks() uint64 {
	if !p.pending {
		return 0
	}
	if p.control&2 == 0 {
		return ^uint64(0)
	}
	period := uint64(32) >> ((p.control >> 2) & 3)
	if p.secondByte {
		return period - p.phase
	}
	return 2*period - p.phase
}

func (p *parallelLCD) advance(ticks uint64) {
	if p.control&2 == 0 || p.count == 0 {
		return
	}
	// Each output byte takes one TX clock at 13 MHz / {8,4,2,1}.
	// The functional board runs on a 52 MHz time base.
	period := uint64(32) >> ((p.control >> 2) & 3)
	p.phase += ticks
	for p.phase >= period && p.count > 0 {
		p.phase -= period
		word := p.fifo[p.head]
		lowFirst := p.control&(1<<10) != 0
		if lowFirst != p.secondByte {
			p.dataPins = byte(word)
		} else {
			p.dataPins = byte(word >> 8)
		}
		if p.secondByte {
			p.count--
			p.head = (p.head + 1) % len(p.fifo)
			if p.pending {
				p.fifo[(p.head+p.count)%len(p.fifo)] = p.pendingWord
				p.count++
				p.pending = false
			}
		}
		p.secondByte = !p.secondByte
	}
	if p.count == 0 {
		p.phase = 0
	}
}
