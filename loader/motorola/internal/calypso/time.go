package calypso

import "fmt"
import "github.com/mirusu400/aram-core/system"
import "github.com/mirusu400/aram-core/cpu"

// BootClock advances the TPU GSM timebase after the firmware enables its
// clock. At the 52 MHz MCU configuration used by both images a GSM frame
// (60/13 ms) spans 240000 cycles. Virtual time uses one cycle per instruction.
type BootClock struct {
	wdog           *registerBank
	wdogPhase      uint64
	timers         [2]*registerBank
	prescale       [2]uint64
	source         uint
	iota           *IotaSPI
	gpio, irq      *registerBank
	tpu            *tpu
	cpu            system.InterruptLineSink
	elapsed, phase uint64
	pending        uint16
	irqActive      bool
}

func NewBootClock(iota *IotaSPI) *BootClock                   { return &BootClock{iota: iota} }
func (c *BootClock) ConnectCPU(core system.InterruptLineSink) { c.cpu = core }
func (c *BootClock) Advance(retired uint64) error {
	c.elapsed += retired
	// Release the power key after a one-second press. Both the PMIC and key
	// matrix see the same contact transition.
	if c.elapsed >= 52_000_000 && c.gpio.powerKey {
		c.gpio.powerKey = false
		c.iota.SetPowerKey(false)
	}
	if c.tpu.control&0x400 != 0 {
		c.phase += retired
		if c.phase >= 240000 {
			c.phase %= 240000
			if c.tpu.irqMask&1 == 0 {
				c.pending |= 1 << 4
			}
		}
	}
	for i, t := range c.timers {
		ctrl := t.values[0]
		if ctrl&0x21 != 0x21 {
			continue
		}
		// The timer takes the 13 MHz peripheral clock, then divides by
		// 2^(PTV+1). Scale from the 52 MHz virtual instruction clock.
		divisor := uint64(8) << ((ctrl >> 2) & 7)
		c.prescale[i] += retired
		ticks := c.prescale[i] / divisor
		c.prescale[i] %= divisor
		left := uint64(t.values[4]) + 1
		if ticks < left {
			t.values[4] -= uint16(ticks)
			continue
		}
		c.pending |= 1 << uint(i+1)
		if ctrl&2 == 0 {
			t.values[0] &^= 1
			t.values[4] = 0
			continue
		}
		period := uint64(t.values[2]) + 1
		t.values[4] = t.values[2] - uint16((ticks-left)%period)
	}
	// The watchdog uses the dedicated 32.768 kHz oscillator.
	wd := c.wdog
	if wd.values[0]&0x80 != 0 {
		div := uint64(52_000_000) << ((wd.values[0] >> 9) & 7)
		c.wdogPhase += retired * 32768
		ticks := c.wdogPhase / div
		c.wdogPhase %= div
		left := uint64(wd.values[2]) + 1
		if ticks < left {
			wd.values[2] -= uint16(ticks)
		} else {
			if wd.values[4]&0x8000 != 0 {
				return fmt.Errorf("Calypso watchdog expired")
			}
			c.pending |= 1
			if wd.values[0]&0x100 != 0 {
				wd.values[2] = wd.watchdogLoad - uint16((ticks-left)%(uint64(wd.watchdogLoad)+1))
			} else {
				wd.values[2] = 0
				wd.values[0] &^= 0x80
			}
		}
	}
	return c.updateIRQ()
}
func (c *BootClock) updateIRQ() error {
	if c.cpu == nil {
		return nil
	}
	if !c.irqActive {
		ready := c.pending &^ c.irq.values[8]
		best := uint16(64)
		for n := uint(0); n < 16; n++ {
			cfg := c.irq.values[0x20+uint16(n)*2]
			priority := (cfg >> 1) & 31
			if ready&(1<<n) != 0 && cfg&1 == 0 && priority < best {
				best = priority
				c.source = n
				c.irqActive = true
			}
		}
	}
	return c.cpu.SetInterruptLine(cpu.InterruptIRQ, c.irqActive)
}
