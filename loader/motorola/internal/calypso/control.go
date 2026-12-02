// Package calypso models the Calypso peripherals used by Compal phones.
package calypso

import (
	"errors"
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// ErrWatchdogReset signals the MCU reset output on expiry or a failed key sequence.
var ErrWatchdogReset = errors.New("Calypso watchdog reset")

// The configuration halfwords below follow TI CAL207 (v1.05) and the
// CalypsoLite map in CAL000. Unknown addresses remain bus faults.
type halfword struct {
	offset, reset, mask uint16
}
type registerBank struct {
	irq          *BootClock
	clock        *BootClock
	powerKey     bool
	base         uint32
	defs         []halfword
	values       map[uint16]uint16
	watchdogKey  bool
	watchdogLoad uint16
}

func (b *registerBank) Reset() error {
	b.values = make(map[uint16]uint16, len(b.defs))
	for _, d := range b.defs {
		b.values[d.offset] = d.reset
	}
	b.watchdogKey = false
	b.watchdogLoad = 0xfffd
	return nil
}
func (b *registerBank) byteBus() bool { return b.base == 0xfffe1800 || b.base == 0xfffe8800 }

func (b *registerBank) byteLane(offset uint32) bool {
	switch b.base {
	case 0xfffe3800, 0xfffe6800:
		return offset == 0
	case 0xfffffd00:
		return offset == 4
	case 0xfffffa00:
		return offset == 0x14
	case 0xfffe4800:
		return offset == 0xa || offset == 0xe || offset == 0x10 || offset == 0x12
	default:
		return b.byteBus()
	}
}

func (b *registerBank) Read(offset uint32, width system.Width) (uint32, error) {
	if b.irq != nil && (width == system.Width16 || (offset == 0x10 && width == system.Width8)) {
		switch offset {
		case 0:
			return b.irq.pending & 0xffff, nil
		case 2:
			return b.irq.pending >> 16, nil
		case 0x10:
			if b.irq.irqActive {
				if b.irq.source != 19 && b.irq.source != 12 && b.irq.source != 8 {
					b.irq.pending &^= 1 << b.irq.source
				}
				return uint32(b.irq.source), nil
			}
			return 0, nil
		}
	}
	v, ok := b.values[uint16(offset)]
	if !ok {
		return 0, fmt.Errorf("unknown Calypso register %#x", b.base+offset)
	}
	if width == system.Width8 && b.byteLane(offset) {
		return uint32(uint8(v)), nil
	}
	if (width == system.Width16 || width == system.Width8) && b.base == 0xfffe2000 && offset == 0x1a {
		b.values[0x1a] = 0
		b.clock.pending &^= 1 << 19
		return uint32(v), b.clock.updateIRQ()
	}
	if width == system.Width16 && !b.byteBus() {
		return uint32(v), nil
	}
	if width == system.Width32 {
		// ARM word reads on the 16-bit GPIO bus span two halfwords. The
		// DPLL exposes just one halfword, also sampled with LDR at reset.
		if b.base == 0xffff9800 && offset == 0 {
			return uint32(v), nil
		}
		if b.base == 0xfffe4800 {
			if high, ok := b.values[uint16(offset+2)]; ok {
				return uint32(v) | uint32(high)<<16, nil
			}
		}
	}
	return 0, fmt.Errorf("unsupported Calypso register read at %#x width %d", b.base+offset, width)
}
func (b *registerBank) Write(offset uint32, width system.Width, value uint32) error {
	address := b.base + offset
	if !(width == system.Width16 && !b.byteBus() || width == system.Width8 && b.byteLane(offset)) {
		return fmt.Errorf("unsupported Calypso register write at %#x width %d", address, width)
	}
	if b.irq != nil && (offset == 0 || offset == 2) {
		// CAL207 section 16.4: writing zero clears an edge capture.
		if offset == 0 {
			b.irq.pending &= (value & 0xffff) | 0xffff0000
		} else {
			b.irq.pending &= (value << 16) | 0xffff
		}
		if b.irq.ulpd.values[0x1a] != 0 {
			b.irq.pending |= 1 << 19
		}
		return b.irq.updateIRQ()
	}
	for _, d := range b.defs {
		if uint32(d.offset) != offset {
			continue
		}
		v := uint16(value)
		switch address {
		case 0xffffc000:
			// CAL207 section 6.8. Once clocked, each channel's
			// reset request completes and the bit returns high.
			if v&4 != 0 {
				return fmt.Errorf("GEA processing is not modeled")
			}
			if v&8 != 0 {
				v |= 3
			}
		case 0xfffe1810:
			b.values[0x11] = (b.values[0x11] &^ 2) | (v&1)<<1
		case 0xfffe1811: // alarm and power-up are write-one-to-clear
			b.values[0x11] &^= v & 0xc0
			return nil
		case 0xfffff802:
			b.watchdogLoad = v
		case 0xfffff804:
			// CAL207 section 21.5 defines an independent enable bit and an
			// eight-bit disable key. A bad second key asserts MCU reset.
			if v&0x8000 != 0 {
				b.values[4] = 0x8000
			}
			if b.watchdogKey {
				b.watchdogKey = false
				if byte(v) != 0xa0 {
					return ErrWatchdogReset
				}
				b.values[4] = 0
				return nil
			}
			b.watchdogKey = byte(v) == 0xf5
			return nil
		case 0xfffffd00:
			// CAL207 19.3: BIG_SLEEP gates instruction issue when cleared.
			// The interrupt controller restores the enable on IRQ_SET.
			if v&1 == 0 && b.clock != nil && b.clock.halt != nil {
				b.clock.halt.Request()
			}
		case 0xffff9800:
			// LOCK is read-only, tracking PLL_ENABLE after settling. The
			// startup probe models the settled frequency, not analog lock time.
			v = (v &^ 3) | 2 | ((v >> 4) & 1)
			b.values[d.offset] = v
			return nil
		case 0xfffe481c: // input latch is driven by hardware; writes do not change it
			return nil
		case 0xfffffa14: // new IRQ/FIQ agreement is a strobe
			b.values[d.offset] = 0
			if v&1 != 0 {
				b.irq.irqActive = false
				return b.irq.updateIRQ()
			}
			return nil
		case 0xfffe2014: // GSM timer LOAD self-clears
			v &^= 1
		case 0xfffe3800, 0xfffe6800:
			if v&1 != 0 && b.values[0]&1 == 0 {
				b.values[4] = b.values[2]
			}
		case 0xffffff08:
			if v != 0 {
				return fmt.Errorf("Calypso MPU enable is unsupported")
			}
		}
		if d.mask == 0 {
			return fmt.Errorf("read-only Calypso register %#x", address)
		}
		b.values[d.offset] = (b.values[d.offset] &^ d.mask) | (v & d.mask)
		if b.base == 0xfffe4800 && (offset == 0xc || offset == 0x18) {
			b.clock.sampleKeyboard()
			return b.clock.updateIRQ()
		}
		if b.irq != nil {
			return b.irq.updateIRQ()
		}
		return nil
	}
	return fmt.Errorf("unknown Calypso register %#x", address)
}

// MapBootControls installs the clock, pinmux, bus, interrupt-mask, and
// low-power configuration registers used to enter the application.
func MapBootControls(bus *system.Bus, clock *BootClock) error {
	var memoryInterface, pinmux *registerBank
	irq := []halfword{{0x08, 0xffff, 0xffff}, {0x0a, 0x1f, 0x1f}, {0x14, 0, 3}}
	// Handset firmware initializes ILRs for sources 0..21.
	for n := uint16(0); n <= 21; n++ {
		irq = append(irq, halfword{0x20 + 2*n, 0, 0x7f})
	}
	for _, block := range []struct {
		name       string
		base, size uint32
		regs       []halfword
	}{
		{"pwt", 0xfffe8800, 3, []halfword{{0, 0, 0x3f}, {1, 0, 0x7f}, {2, 0, 3}}},
		{"rtc", 0xfffe1800, 0x16, []halfword{{0, 0, 0x7f}, {1, 0, 0x7f}, {2, 0, 0xbf}, {3, 1, 0x3f}, {4, 1, 0x1f}, {5, 0, 0xff}, {6, 0, 7}, {8, 0, 0x7f}, {9, 0, 0x7f}, {0xa, 0, 0xbf}, {0xb, 1, 0x3f}, {0xc, 1, 0x1f}, {0xd, 0, 0xff}, {0x10, 0, 0x7f}, {0x11, 0x80, 0xc0}, {0x12, 0, 0xf}, {0x13, 0, 0xff}, {0x14, 0, 0xff}, {0x15, 0x27, 0x3f}}},
		{"ulpd", 0xfffe2000, 0x26, []halfword{{0, 0, 0xffff}, {2, 0, 0xfff}, {0x10, 0, 7}, {0x14, 2, 3}, {0x16, 0, 0xffff}, {0x18, 1, 0}, {0x1a, 0, 0}, {0x1c, 0x3f, 0x3f}, {0x1e, 0xfff, 0xfff}, {0x20, 0xfff, 0xfff}, {0x22, 0, 0x1f}, {0x24, 0, 0xff}}},
		{"timer1", 0xfffe3800, 6, []halfword{{0, 0, 0xff}, {2, 0, 0xffff}, {4, 0, 0}}},
		{"gpio", 0xfffe4800, 0x1e, []halfword{{0, 0, 0}, {2, 0, 0xffff}, {4, 0xffff, 0xffff}, {6, 0xffd3, 0xffff}, {8, 0, 0xffff}, {0xa, 0xffff, 0}, {0xc, 0x1f, 0x1f}, {0xe, 0, 3}, {0x10, 0x3f, 0x3f}, {0x12, 0x3f, 0x3f}, {0x14, 0, 0x3f}, {0x16, 2, 0}, {0x18, 0, 3}, {0x1a, 0, 0xf}, {0x1c, 0, 0}}},
		{"timer2", 0xfffe6800, 6, []halfword{{0, 0, 0xff}, {2, 0, 0xffff}, {4, 0, 0}}},
		{"pinmux", 0xfffef000, 0xe, []halfword{{4, 0, 0x7ff}, {6, 0, 0xfe}, {8, 0, 0xffff}, {0xa, 0, 0xfff}, {0xc, 0, 0xffff}}},
		{"uart-select", 0xffff6000, 2, []halfword{{0, 0, 3}}},
		{"dpll", 0xffff9800, 4, []halfword{{0, 0x2006, 0xfffc}}},
		{"gea", 0xffffc000, 6, []halfword{{0, 3, 0x3f}, {2, 0, 0}, {4, 0, 0}}},
		{"watchdog", 0xfffff800, 6, []halfword{{0, 2, 0xf80}, {2, 0xfffd, 0xffff}, {4, 0x8000, 0x80ff}}},
		{"rhea", 0xfffff900, 6, []halfword{{0, 0xffe0, 0xffff}, {2, 0x3e0, 0x3ff}, {4, 3, 3}}},
		{"interrupt", 0xfffffa00, 0x4c, irq},
		{"memory-interface", 0xfffffb00, 0x12, []halfword{{0, 0xe3f, 0xfff}, {2, 0xe3f, 0xfff}, {4, 0xe3f, 0xfff}, {6, 0xe3f, 0xfff}, {8, 0x300, 0xfff}, {0xa, 0xe3f, 0xfff}, {0xc, 0x300, 0xfff}, {0xe, 0, 0x7f}, {0x10, 0x200, 0xfff}}},
		{"dma", 0xfffffc00, 4, []halfword{{0, 0x3e, 0x3f}, {2, 0xf, 0xf}}},
		{"clock", 0xfffffd00, 0xa, []halfword{{0, 0x1081, 0x1fff}, {2, 0x11, 0xff}, {4, 6, 0xf}, {8, 1, 7}}},
		{"mpu", 0xffffff08, 2, []halfword{{0, 0, 0x1f}}},
	} {
		dev := &registerBank{base: block.base, defs: block.regs}
		dev.Reset()
		if block.base != 0xfffe1800 {
			clock.resetBanks = append(clock.resetBanks, dev)
		}
		switch block.base {
		case 0xfffe2000:
			clock.ulpd = dev
			dev.clock = clock
		case 0xfffffd00:
			clock.resetControl = dev
			dev.clock = clock
		case 0xfffff800:
			clock.wdog = dev
		case 0xfffe3800:
			clock.timers[0] = dev
		case 0xfffe6800:
			clock.timers[1] = dev
		case 0xfffffa00:
			clock.irq = dev
			dev.irq = clock
		case 0xfffe4800:
			clock.gpio = dev
			dev.clock = clock
			dev.powerKey = true
		case 0xfffffb00:
			memoryInterface = dev
		case 0xfffef000:
			pinmux = dev
		}
		if err := bus.MapMMIO(block.name, block.base, block.size, dev); err != nil {
			return err
		}
	}
	// Both applications issue a write strobe on this external CS3 address
	// during initialization. A programmed-wait-state MEMIF write completes
	// after the programmed count, independently of the external target. No
	// external device identification or read response is inferred.
	if err := mapSIM(bus, clock); err != nil {
		return err
	}
	if err := mapTPU(bus, clock); err != nil {
		return err
	}
	return bus.MapMMIO("external-cs3", 0x02700000, 2, &externalCS3{mem: memoryInterface, pins: pinmux})
}

type externalCS3 struct {
	mem, pins *registerBank
	data      uint16
}

func (d *externalCS3) Reset() error { d.data = 0; return nil }
func (d *externalCS3) Read(uint32, system.Width) (uint32, error) {
	return 0, fmt.Errorf("external CS3 read data is unknown")
}
func (d *externalCS3) Write(off uint32, w system.Width, v uint32) error {
	cs := d.mem.values[6]
	// WE=1, DVS=16-bit, programmed wait states, and address line 22 enabled.
	if off != 0 || w != system.Width16 || cs&0xe0 != 0xa0 || d.mem.values[0x10]&4 != 0 || d.pins.values[6]&8 == 0 {
		return fmt.Errorf("unsupported external CS3 bus cycle")
	}
	d.data = uint16(v)
	return nil
}
