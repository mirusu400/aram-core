package f3

import (
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

// The functional board assigns one 52 MHz ARM clock tick per instruction.
const ticksPerQBit = 48
const mcuFrameTicks = 5000 * ticksPerQBit

// TI SWPU092J chapters 12 and 16 describe the standard 32-input interrupt
// controller and the timing unit. IRQ4/IRQ5 are frame/page edge events;
// IRQ28 is the dedicated ABB I2C controller's level-sensitive interrupt.

type locoClock struct {
	lcd                parallelLCD
	watchdogs          [2]*locoWatchdog
	halt               *system.CPUHaltLine
	gated              bool
	cpu                system.InterruptLineSink
	tpu                *timingUnit
	drp                *drpLoader
	i2c                *tritonI2C
	mask, edge, levels uint32
	config             [32]uint16
	source             [2]int // IRQ, FIQ; -1 means no interrupt in service
	phase, qbitResidue uint64
}

func (c *locoClock) Reset() error {
	c.mask = 0xffffffff
	c.gated = false
	c.phase, c.qbitResidue, c.edge, c.levels = 0, 0, 0, 0
	c.source = [2]int{-1, -1}
	clear(c.config[:])
	return c.signal()
}
func (c *locoClock) ConnectCPU(sink system.InterruptLineSink) { c.cpu = sink }

func (c *locoClock) ConnectCPUHalt(h *system.CPUHaltLine) {
	c.halt = h
	c.lcd.wait = h
}

func (c *locoClock) signal() error {
	if c.cpu == nil {
		return nil
	}
	ready := c.pending() &^ c.mask
	for line, input := range []cpu.InterruptLine{cpu.InterruptIRQ, cpu.InterruptFIQ} {
		if c.source[line] < 0 {
			best := uint16(32)
			for i, cfg := range c.config {
				if ready&(1<<i) != 0 && int(cfg&1) == line && cfg>>2 < best {
					c.source[line] = i
					best = cfg >> 2
				}
			}
		}
		if c.source[line] >= 0 {
			c.gated = false
		}
		if err := c.cpu.SetInterruptLine(input, c.source[line] >= 0); err != nil {
			return err
		}
	}
	return nil
}

func (c *locoClock) sampleI2C() error {
	return c.setInput(28, c.i2c.status&c.i2c.config[1]&0x1f != 0)
}

// setInput uses a logical asserted level, independent of the electrical
// polarity of the peripheral pin. Edge inputs retain a transition until SIR.
func (c *locoClock) setInput(source uint, asserted bool) error {
	bit := uint32(1) << source
	was := c.levels&bit != 0
	if asserted {
		c.levels |= bit
	} else {
		c.levels &^= bit
	}
	if !was && asserted && c.config[source]&2 != 0 {
		c.edge |= bit
	}
	return c.signal()
}

func (c *locoClock) pending() uint32 {
	bits := c.edge
	for i, cfg := range c.config {
		if cfg&2 == 0 {
			bits |= c.levels & (1 << i)
		}
	}
	return bits
}

func (c *locoClock) Advance(ticks uint64) error {
	for _, w := range c.watchdogs {
		if w != nil {
			if err := w.Advance(ticks); err != nil {
				return err
			}
		}
	}
	if c.tpu != nil && c.tpu.ctrl&0x401 == 0x400 {
		c.phase += ticks
		if c.phase >= mcuFrameTicks {
			c.phase %= mcuFrameTicks
			if c.tpu.irqMask&1 == 0 {
				c.edge |= 1 << 4
			}
		}
	}
	c.lcd.advance(ticks)
	c.qbitResidue += ticks
	delta := c.qbitResidue / ticksPerQBit
	c.qbitResidue %= ticksPerQBit
	if c.drp != nil && delta != 0 {
		if err := c.drp.AdvanceQuarterBits(delta); err != nil {
			return err
		}
	}
	return c.signal()
}

// CanProveReadOnly reports whether a short, read-only guest sequence can be
// replayed without a clock transition changing its architectural inputs.
func (c *locoClock) CanProveReadOnly(ticks uint64) bool {
	if c.lcd.count != 0 {
		return false
	}
	for _, w := range c.watchdogs {
		if w != nil && w.active && ticks >= w.ticks {
			return false
		}
	}
	if c.gated || c.source != [2]int{-1, -1} || c.pending()&^c.mask != 0 {
		return false
	}
	if c.tpu.ctrl&0x401 == 0x400 && c.tpu.irqMask&1 == 0 && ticks >= mcuFrameTicks-c.phase {
		return false
	}
	return c.drp.regOnRemaining == 0 || (ticks+c.qbitResidue)/ticksPerQBit < uint64(c.drp.regOnRemaining)
}

func (c *locoClock) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width16 && !(w == system.Width8 && (off == 0x10 || off == 0x12 || off == 0x14)) {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 0, 2:
		return (c.pending() >> (8 * off)) & 0xffff, nil
	case 8, 10:
		return (c.mask >> (8 * (off - 8))) & 0xffff, nil
	case 0x10, 0x12:
		src := c.source[(off-0x10)/2]
		if src < 0 {
			return 0, nil
		}
		if c.config[src]&2 != 0 {
			c.edge &^= 1 << src
		}
		return uint32(src), nil
	case 0x14:
		return 0, nil
	}
	if off >= 0x20 && off < 0x60 && off&1 == 0 {
		return uint32(c.config[(off-0x20)/2]), nil
	}
	return 0, fmt.Errorf("unmodeled LoCosto INTH read %#x", off)
}
func (c *locoClock) Write(off uint32, w system.Width, v uint32) error {
	if w != system.Width16 && !(w == system.Width8 && off == 0x14) {
		return system.ErrInvalidWidth
	}
	switch off {
	case 0, 2:
		c.edge &^= (^v & 0xffff) << (8 * off)
	case 8, 10:
		shift := 8 * (off - 8)
		c.mask = c.mask&^(0xffff<<shift) | (v&0xffff)<<shift
	case 0x14:
		for i := range c.source {
			if v&(1<<i) != 0 {
				c.source[i] = -1
			}
		}
	default:
		if off < 0x20 || off >= 0x60 || off&1 != 0 {
			return fmt.Errorf("unmodeled LoCosto INTH write %#x", off)
		}
		c.config[(off-0x20)/2] = uint16(v) & 0x7f
	}
	return c.signal()
}
