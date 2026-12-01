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
	lcr, efr, mdr, dll, dlh, ier   byte
	mcr, tcr, scr, tlr, spr, xoff2 byte
	fifo, txIRQ                    bool
	modem                          bool
}

func NewUART() *UART      { return &UART{mdr: 7} }
func NewModemUART() *UART { return &UART{mdr: 7, modem: true} }

func (u *UART) Reset() error {
	*u = UART{mdr: 7, modem: u.modem}
	return nil
}

func (u *UART) Read(offset uint32, width system.Width) (uint32, error) {
	// C155 uses unaligned ARM7 LDRs to read LCR and IER. The ARM bus
	// fetches an aligned word; the core then rotates the desired lane down.
	if offset == 0 && width == system.Width32 {
		var word uint32
		for lane := uint32(0); lane < 4; lane++ {
			value, err := u.Read(lane, system.Width8)
			if err != nil {
				return 0, err
			}
			word |= value << (lane * 8)
		}
		return word, nil
	}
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
		// An empty receiver drives zero; reading it supplies no new data.
		return 0, nil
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
	case 4:
		if u.lcr != 0xbf {
			return uint32(u.mcr), nil
		}
	case 5:
		if u.lcr != 0xbf {
			return 0x60, nil // both TX stages empty, RX data-ready clear
		}
	case 8:
		return uint32(u.mdr), nil
	case 6:
		if u.efr&0x10 != 0 && u.mcr&0x40 != 0 {
			return uint32(u.tcr), nil
		}
		if u.lcr != 0xbf {
			return 0, nil
		} // modem inputs deasserted
	case 7:
		if u.efr&0x10 != 0 && u.mcr&0x40 != 0 {
			return uint32(u.tlr), nil
		}
		if u.lcr == 0xbf {
			return uint32(u.xoff2), nil
		}
		return uint32(u.spr), nil
	case 0x10:
		return uint32(u.scr), nil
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
		} else if u.mdr == 0 || (u.modem && u.mdr == 2) {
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
	case 4:
		if u.lcr != 0xbf {
			if u.efr&0x10 == 0 {
				b = u.mcr&0xe0 | b&0x1f
			}
			u.mcr = b
			return nil
		}
	case 6:
		if u.efr&0x10 != 0 && u.mcr&0x40 != 0 {
			u.tcr = b
			return nil
		}
	case 0x10:
		u.scr = b & 0x3f
		return nil
	case 7:
		if u.efr&0x10 != 0 && u.mcr&0x40 != 0 {
			u.tlr = b
		} else if u.lcr == 0xbf {
			u.xoff2 = b
		} else {
			u.spr = b
		}
		return nil
	case 8:
		// With RX disconnected the modem remains in autobaud detection.
		if b == 0 || b == 7 || (b == 2 && u.modem) {
			u.mdr = b
			return nil
		}
	}
	return fmt.Errorf("unsupported Calypso UART write at %#x (LCR %#x, value %#x)", offset, u.lcr, b)
}
