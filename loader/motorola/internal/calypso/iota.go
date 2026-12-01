package calypso

import (
	"fmt"
	"github.com/mirusu400/aram-core/system"
)

// IotaSPI connects the Calypso serial master to the Iota analog baseband on
// chip select zero. Transfers complete synchronously. The Iota read response
// appears one command later on the independent MCU serial interface.
type IotaSPI struct {
	setup1, setup2, control, status uint16
	txHi, txLo, rx, nextRX          uint16
	page                            int
	regs                            [2][32]uint16
	enabled                         uint16
}

func NewIotaSPI() *IotaSPI {
	d := &IotaSPI{}
	d.Reset()
	return d
}
func (d *IotaSPI) Reset() error {
	*d = IotaSPI{setup1: 0x30}
	// Cold start by power key, battery installed, no charger.
	d.regs[0][31] = 1
	d.regs[1][30] = 7
	return nil
}

func (d *IotaSPI) Read(at uint32, w system.Width) (uint32, error) {
	if w != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch at {
	case 0:
		return uint32(d.setup1), nil
	case 2:
		return uint32(d.setup2), nil
	case 4:
		return uint32(d.control), nil
	case 6:
		if d.setup1&1 != 0 {
			return uint32(d.status), nil
		}
	case 0xc:
		return uint32(d.rx), nil
	case 0xe:
		return 0, nil // 16-bit response is right-aligned
	}
	return 0, fmt.Errorf("unsupported Calypso SPI read at %#x", at)
}

func (d *IotaSPI) Write(at uint32, w system.Width, val uint32) error {
	if w != system.Width16 {
		return system.ErrInvalidWidth
	}
	v := uint16(val)
	switch at {
	case 0:
		d.setup1 = v & 0x3f
	case 2:
		if d.setup1&1 == 0 {
			return fmt.Errorf("Calypso SPI clock disabled")
		}
		d.setup2 = v & 0x7fff
	case 8:
		d.txLo = v
	case 0xa:
		d.txHi = v
	case 4:
		mode := v & 3
		if mode != 0 {
			if d.setup1&1 == 0 || v>>7&7 != 0 || v>>2&31 != 15 || mode == 3 {
				return fmt.Errorf("unsupported Calypso SPI transfer %#x", v)
			}
			response := d.nextRX
			if err := d.command(d.txHi); err != nil {
				return err
			}
			if mode == 1 {
				d.rx = response
			}
			d.status = mode
		}
		d.control = v & 0x3fc
	default:
		return fmt.Errorf("unsupported Calypso SPI write at %#x", at)
	}
	return nil
}

func (d *IotaSPI) command(word uint16) error {
	addr := int(word >> 1 & 31)
	val := word >> 6
	if word&1 != 0 {
		switch {
		case addr == 1:
			d.nextRX = d.regs[0][1] << 6
		case addr == 27:
			d.nextRX = d.regs[0][27] << 6
			d.regs[0][27] = 0 // reading interrupt status acknowledges it
		case d.page == 0 && (addr == 31 || addr == 24):
			d.nextRX = d.regs[0][addr] << 6
		case d.page == 1 && (addr == 30 || addr == 31 || addr == 29 || addr == 23):
			d.nextRX = d.regs[1][addr] << 6
		default:
			return fmt.Errorf("unsupported Iota read page %d register %d", d.page, addr)
		}
		return nil
	}
	if addr == 1 {
		switch val & 3 {
		case 1:
			d.page = 0
		case 2:
			d.page = 1
		default:
			return fmt.Errorf("unsupported Iota page selection %#x", val)
		}
		d.regs[0][1] = val & 3
		return nil
	}
	switch {
	case d.page == 0 && (addr == 4 || addr == 5):
		// TOGBR1/2 use adjacent reset/set strobes, one pair per function.
		shift := uint(0)
		pairs := 5
		if addr == 5 {
			shift = 5
			pairs = 2
		}
		for bit := 0; bit < pairs; bit++ {
			mask := uint16(1) << (uint(bit) + shift)
			if val&(1<<(2*bit)) != 0 {
				d.enabled &^= mask
			}
			if val&(2<<(2*bit)) != 0 {
				d.enabled |= mask
			}
		}
	case d.page == 1 && (addr == 30 || addr == 31 || addr == 29 || addr == 23 || addr == 21):
		d.regs[1][addr] = val
	default:
		return fmt.Errorf("unsupported Iota write page %d register %d value %#x", d.page, addr, val)
	}
	return nil
}
