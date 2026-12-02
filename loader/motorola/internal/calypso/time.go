package calypso

import (
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

// BootClock advances the TPU GSM timebase after the firmware enables its
// clock. At the 52 MHz MCU configuration used by both images a GSM frame
// (60/13 ms) spans 240000 cycles. Virtual time uses one cycle per instruction.
type BootClock struct {
	halt           *system.CPUHaltLine
	resetBanks     []*registerBank
	resetControl   *registerBank
	wdog           *registerBank
	wdogPhase      uint64
	ulpd           *registerBank
	sleepPhase     uint64
	timers         [2]*registerBank
	prescale       [2]uint64
	source         uint
	iota           *IotaSPI
	gpio, irq      *registerBank
	contacts       [5]uint16
	sim            *simController
	tpu            *tpu
	cpu            system.InterruptLineSink
	elapsed, phase uint64
	pending        uint32
	irqActive      bool
}

func NewBootClock(iota *IotaSPI) *BootClock                   { return &BootClock{iota: iota} }
func (c *BootClock) ConnectCPU(core system.InterruptLineSink) { c.cpu = core }
func (c *BootClock) ConnectCPUHalt(h *system.CPUHaltLine)     { c.halt = h }
func (c *BootClock) Advance(retired uint64) error {
	c.elapsed += retired
	c.iota.advanceSIM(retired)
	c.iota.advanceADC(retired)
	if c.sim != nil {
		c.sim.advance()
	}
	// Release the power key after a one-second press. Both the PMIC and key
	// matrix see the same contact transition.
	if c.elapsed >= 52_000_000 && c.gpio.powerKey {
		c.gpio.powerKey = false
		c.iota.SetPowerKey(c.contacts[4]&(1<<4) != 0)
		c.sampleKeyboard()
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
	// CAL207 Ch.29: the ULPD counts GSM frames during a scheduled sleep.
	if c.ulpd.values[0x14]&2 == 0 {
		c.sleepPhase += retired
		if frames := c.sleepPhase / 240000; frames > 0 {
			c.sleepPhase %= 240000
			value := uint64(c.ulpd.values[0x18])
			if frames >= value {
				c.ulpd.values[0x18] = 0
				c.ulpd.values[0x14] |= 2
				c.ulpd.values[0x1a] = 1
				c.pending |= 1 << 19
			} else {
				c.ulpd.values[0x18] -= uint16(frames)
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
	// The 13 MHz peripheral reference is divided by 14 for the watchdog.
	// TI's Calypso timer training gives 2.156 us at PTV=0 and a full
	// 18.07 s interval at PTV=7. Watchdog mode forces PTV=7.
	// The MCU clock above runs at four times the peripheral reference.
	wd := c.wdog
	if wd.values[0]&0x80 != 0 {
		ptv := (wd.values[0] >> 9) & 7
		if wd.values[4]&0x8000 != 0 {
			ptv = 7
		}
		div := uint64(4*14) << (ptv + 1)
		c.wdogPhase += retired
		ticks := c.wdogPhase / div
		c.wdogPhase %= div
		left := uint64(wd.values[2]) + 1
		if ticks < left {
			wd.values[2] -= uint16(ticks)
		} else {
			if wd.values[4]&0x8000 != 0 {
				return ErrWatchdogReset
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
	// The Iota's active-low INT2 output drives Calypso external IRQ 12.
	if c.iota.interruptPending() {
		c.pending |= 1 << 12
	} else {
		c.pending &^= 1 << 12
	}
	if c.gpio != nil && c.gpio.values[0x16]&1 != 0 && c.gpio.values[0x18]&1 == 0 {
		c.pending |= 1 << 8
	} else {
		c.pending &^= 1 << 8
	}
	if c.cpu == nil {
		return nil
	}
	if !c.irqActive {
		ready := c.pending &^ (uint32(c.irq.values[8]) | uint32(c.irq.values[0xa])<<16)
		best := uint16(64)
		for n := uint(0); n < 21; n++ {
			cfg := c.irq.values[0x20+uint16(n)*2]
			priority := (cfg >> 1) & 31
			if ready&(1<<n) != 0 && cfg&1 == 0 && priority < best {
				best = priority
				c.source = n
				c.irqActive = true
			}
		}
	}
	if c.irqActive {
		c.resetControl.values[0] |= 1
	}
	return c.cpu.SetInterruptLine(cpu.InterruptIRQ, c.irqActive)
}

// WatchdogReset resets the MCU peripheral registers. The RTC and key contact
// stay powered. CNTL_RST records the hardware watchdog as the last reset cause.
func (c *BootClock) WatchdogReset() {
	for _, b := range c.resetBanks {
		b.Reset()
	}
	c.resetControl.values[4] |= 8
	*c.tpu = tpu{control: 0x81}
	c.pending, c.irqActive, c.phase, c.wdogPhase = 0, false, 0, 0
	c.prescale = [2]uint64{}
	c.sleepPhase = 0
	c.sampleKeyboard()
	if c.sim != nil {
		c.sim.Reset()
	}
}
