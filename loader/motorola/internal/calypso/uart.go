// Package calypso models peripherals on the Compal C1xx boards.
package calypso

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// UART models the polled, unconnected serial port used by Compal's reset
// loader. Register banks follow TI CAL207 v1.05, section 33. The transmitter
// drains synchronously and there is no external RX or modem-control input.
type UART struct {
	lcr, efr, mdr, dll, dlh, ier byte
	fifo, txIRQ                  bool
}

func NewUART() *UART { return &UART{mdr: 7} }

func (u *UART) Reset() error {
	*u = UART{mdr: 7}
	return nil
}

func (u *UART) Read(offset uint32, width system.Width) (uint32, error) {
	// The C139 loader enables enhanced access with a halfword RMW of
	// the adjacent EFR and LCR registers. Other word accesses are unknown.
	if offset == 2 && width == system.Width16 && u.lcr == 0xbf {
		return uint32(u.efr) | uint32(u.lcr)<<8, nil
	}
	if width != system.Width8 {
		return 0, system.ErrInvalidWidth
	}
	switch offset {
	case 0:
		if u.lcr&0x80 != 0 {
			return uint32(u.dll), nil
		}
		// RX has no data. The boot loader checks LSR before reading.
	case 1:
		if u.lcr&0x80 != 0 {
			return uint32(u.dlh), nil
		}
		return uint32(u.ier), nil
	case 2:
		if u.lcr == 0xbf {
			return uint32(u.efr), nil
		}
		id := uint32(1)
		if u.txIRQ {
			id = 2
			u.txIRQ = false
		}
		if u.fifo {
			id |= 0xc0
		}
		return id, nil
	case 3:
		return uint32(u.lcr), nil
	case 5:
		if u.lcr != 0xbf {
			return 0x60, nil // both TX stages empty, RX data-ready clear
		}
	case 8:
		return uint32(u.mdr), nil
	}
	return 0, fmt.Errorf("unsupported Calypso UART read at %#x (LCR %#x)", offset, u.lcr)
}

func (u *UART) Write(offset uint32, width system.Width, value uint32) error {
	if offset == 2 && width == system.Width16 && u.lcr == 0xbf {
		u.efr, u.lcr = byte(value), byte(value>>8)
		return nil
	}
	if width != system.Width8 {
		return system.ErrInvalidWidth
	}
	b := byte(value)
	switch offset {
	case 0:
		if u.lcr&0x80 != 0 {
			if u.ier&0x10 == 0 {
				u.dll = b
			}
		} else if u.mdr&7 == 0 {
			u.txIRQ = u.ier&2 != 0
		} else {
			break
		}
		return nil
	case 1:
		if u.lcr&0x80 != 0 {
			if u.ier&0x10 == 0 {
				u.dlh = b
			}
		} else {
			if u.efr&0x10 == 0 {
				b = u.ier&0xf0 | b&0x0f
			}
			if (b^u.ier)&2 != 0 {
				u.txIRQ = b&2 != 0
			}
			u.ier = b
		}
		return nil
	case 2:
		if u.lcr == 0xbf {
			u.efr = b
		} else {
			u.fifo = b&1 != 0
		}
		return nil
	case 3:
		u.lcr = b
		return nil
	case 8:
		if b == 0 || b == 7 {
			u.mdr = b
			return nil
		}
	}
	return fmt.Errorf("unsupported Calypso UART write at %#x (LCR %#x, value %#x)", offset, u.lcr, b)
}
