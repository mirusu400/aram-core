package calypso

import (
	"fmt"
	"slices"
)

// The Compal E86 and E99 share this 5x5 wiring. KEY_OK is the green handset
// key. KEY_MENU is the switch in the center of the navigation pad.
// Matrix coordinates from the OsmocomBB compal keypad map and the E86/E99 boards.
var compalContacts = [5][5]string{
	{"send", "up", "down", "left", "right"},
	{"digit-3", "digit-6", "digit-9", "pound", "soft-right"},
	{"digit-2", "digit-5", "digit-8", "digit-0", "menu"},
	{"digit-1", "digit-4", "digit-7", "star", "soft-left"},
	{"", "", "", "", "end"},
}

func KeyNames() []string {
	var names []string
	for _, column := range compalContacts {
		for _, name := range column {

			if name != "" {
				names = append(names, name)
			}
		}
	}
	return names
}

// TI CAL207 section 24.17: an asserted column pulls each pressed contact's
// row low. IRQ8 is the unmasked keyboard/GPIO level. Reading KBR or KBD_INT
// observes the current pins without consuming the keyboard interrupt.
func (c *BootClock) sampleKeyboard() {
	bank := c.gpio
	rows := uint16(0xffff)
	for col, contacts := range c.contacts {
		if bank.values[0xc]&(1<<col) == 0 {
			rows &^= contacts
		}
	}
	if bank.powerKey && bank.values[0xc]&(1<<4) == 0 {
		rows &^= 1 << 4
	}
	bank.values[0xa] = rows
	// The E86/E99 IRQ8 handlers dispatch the keypad scanner when status bit 0
	// is set. E86 reads 0xfffe4816 at 0x1d86e8 and returns on zero. This is
	// the source status visible to this software; the physical row is active low.
	if rows&0x1f != 0x1f {
		bank.values[0x16] |= 1
	} else {
		bank.values[0x16] &^= 1
	}
}

func (c *BootClock) SetKey(name string, pressed bool) error {
	for col, keys := range compalContacts {
		row := slices.Index(keys[:], name)
		if row < 0 || name == "" {
			continue
		}
		bit := uint16(1) << row
		if pressed {
			c.contacts[col] |= bit
		} else {
			c.contacts[col] &^= bit
		}
		if name == "end" {
			c.iota.SetPowerKey(pressed || c.gpio.powerKey)
		}
		c.sampleKeyboard()
		return c.updateIRQ()
	}
	return fmt.Errorf("unknown Compal key %q", name)
}
