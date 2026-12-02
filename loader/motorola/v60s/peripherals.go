package v60s

import (
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

type registerAccess struct {
	write   bool
	width   system.Width
	offsets []uint16
}

type registerBank struct {
	values             [0x1000]uint32
	readable, writable [0x1000]system.Width
}

func newRegisterBank(layout []registerAccess) *registerBank {
	bank := new(registerBank)
	for _, reg := range layout {
		for _, off := range reg.offsets {
			if reg.write {
				bank.writable[off] |= reg.width
			} else {
				bank.readable[off] |= reg.width
			}
		}
	}
	return bank
}

func (b *registerBank) Reset() error { clear(b.values[:]); return nil }
func permitted(offset uint32, width system.Width, widths *[0x1000]system.Width) bool {
	return offset < uint32(len(widths)) && (width == system.Width8 || width == system.Width16 || width == system.Width32) && widths[offset]&width != 0
}
func (b *registerBank) Read(offset uint32, width system.Width) (uint32, error) {
	if !permitted(offset, width, &b.readable) {
		return 0, fmt.Errorf("unsupported V60s register read at %#x, width %d", offset, width)
	}
	return b.values[offset] & widthMask(width), nil
}
func widthMask(width system.Width) uint32 {
	switch width {
	case system.Width8:
		return 0xff
	case system.Width16:
		return 0xffff
	default:
		return 0xffffffff
	}
}
func (b *registerBank) Write(offset uint32, width system.Width, val uint32) error {
	if !permitted(offset, width, &b.writable) {
		return fmt.Errorf("unsupported V60s register write at %#x, width %d", offset, width)
	}
	mask := widthMask(width)
	b.values[offset] = (b.values[offset] &^ mask) | (val & mask)
	return nil
}

// The SBI controller queues up to three register transactions. The handset
// reads the last received byte from the first response register.
type serialBus struct {
	commands  [3]uint16
	count     int
	responses [3]byte
	devices   [64][128]byte
}

func (s *serialBus) transfer(device uint32) {
	for i, word := range s.commands[:s.count] {
		reg := (word >> 8) & 0x7f
		if word&0x8000 != 0 {
			s.responses[s.count-i-1] = s.devices[device&63][reg]
		} else {
			s.devices[device&63][reg] = byte(word)
		}
	}
	s.count = 0
}

type chipset struct {
	*registerBank
	cpu    system.InterruptLineSink
	timer  uint64
	serial serialBus
	keys   keypad
}

func (c *chipset) Reset() error {
	c.keys = keypad{}
	c.timer = 0
	c.serial = serialBus{}
	if err := c.registerBank.Reset(); err != nil {
		return err
	}
	return c.signalIRQ()
}

func (c *chipset) ConnectCPU(sink system.InterruptLineSink) { c.cpu = sink }
func (c *chipset) signalIRQ() error {
	if c.cpu == nil {
		return nil
	}
	pending := c.values[0xc80]&c.values[0xc94] | c.values[0xc84]&c.values[0xc98]
	return c.cpu.SetInterruptLine(cpu.InterruptIRQ, pending != 0)
}

func (c *chipset) Advance(ticks uint64) error {
	c.keys.bootElapsed += min(ticks, powerOnHold-c.keys.bootElapsed)
	// Model the 5 ms REX interrupt on a 9.6-million-instruction/s timeline.
	const period = 48_000
	c.timer += ticks
	if c.timer < period {
		return nil
	}
	c.timer %= period
	if c.values[0xc94]&0x200 != 0 {
		c.values[0xc80] |= 0x200
		return c.signalIRQ()
	}
	return nil
}
func (c *chipset) Read(offset uint32, w system.Width) (uint32, error) {
	switch offset {
	case 0x7ac:
		if w == system.Width8 {
			return 0x57, nil
		}
	case 0x720, 0x724:
		if w == system.Width16 {
			return 0xffff, nil
		}
	case 0x728, 0x72c:
		if w == system.Width16 || offset == 0x72c && w == system.Width8 {
			return c.keys.gpio(offset, c.values[offset]) & widthMask(w), nil
		}
	case 0xdcc, 0xdd0, 0xdd4:
		if w == system.Width16 {
			return uint32(c.serial.responses[(offset-0xdcc)/4]), nil
		}
	}
	return c.registerBank.Read(offset, w)
}
func (c *chipset) Write(offset uint32, w system.Width, v uint32) error {
	if !permitted(offset, w, &c.writable) {
		return fmt.Errorf("unsupported MSM register write at %#x, width %d", offset, w)
	}
	switch offset {
	case 0xc80, 0xc84, 0xc88, 0xc8c, 0xc90:
		c.values[offset] &^= v
		return c.signalIRQ()
	case 0xdcc:
		if c.serial.count >= len(c.serial.commands) {
			return fmt.Errorf("V60s SBI command FIFO full")
		}
		c.serial.commands[c.serial.count] = uint16(v)
		c.serial.count++
	case 0xdd0:
		if v == 1 && c.serial.count > 0 {
			c.serial.transfer(c.values[0xdc4])
			c.values[0xc84] |= 1
			if err := c.signalIRQ(); err != nil {
				return err
			}
		}
	}
	if err := c.registerBank.Write(offset, w, v); err != nil {
		return err
	}
	if offset == 0xc94 || offset == 0xc98 {
		return c.signalIRQ()
	}
	return nil
}

type handsetIO struct{ *registerBank }

// The battery's single-wire serial port completes each reset/bit strobe.
// With no identification device fitted, the bus floats high and no presence pulse is returned.
func (h *handsetIO) Read(off uint32, w system.Width) (uint32, error) {
	old, err := h.registerBank.Read(off, w)
	if err == nil && off == 0x22 && w == system.Width8 {
		// Presence and data are physical inputs. Keep them valid on the first
		// sample as well as the sample after a command strobe completes.
		const presence, data, strobes = 0x40, 0x08, 0xb0
		old = old&^presence | data
		h.values[off] = old &^ strobes
	}
	return old, err
}
