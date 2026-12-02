package calypso

import (
	"fmt"
	"math/bits"

	"github.com/mirusu400/aram-core/system"
)

// IotaSPI connects the Calypso serial master to the Iota analog baseband on
// chip select zero. Transfers complete synchronously. The Iota read response
// appears one command later on the independent MCU serial interface.
type IotaSPI struct {
	adcRemaining                    uint64
	adcBuffer                       uint16
	tspADC                          bool
	simTurnOn                       uint64
	setup1, setup2, control, status uint16
	txHi, txLo, rx, nextRX          uint16
	page                            int
	regs                            [2][32]uint16
	testTrim                        uint16
	enabled                         uint16
}

func NewIotaSPI() *IotaSPI {
	d := &IotaSPI{}
	d.Reset()
	return d
}
func (d *IotaSPI) Reset() error {
	*d = IotaSPI{setup1: 0x30}
	// Cold start by a depressed PWON key, battery installed, no charger.
	d.regs[0][31] = 0x21 // ONBSTS, inactive remote input
	d.regs[1][29] = 1
	d.regs[1][30] = 0x1f
	return nil
}

// SetPowerKey changes the active-low PWON contact. The latched cause of
// power-up (ONBSTS) survives release of the momentary key.
func (d *IotaSPI) SetPowerKey(pressed bool) {
	if pressed {
		d.regs[0][31] &^= 0x10
	} else {
		d.regs[0][31] |= 0x10
	}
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
		case d.page == 0 && (addr == 7 || addr == 8 || addr == 12 || addr == 13 || addr >= 15 && addr <= 22 || addr == 31 || addr == 30 || addr == 24 || addr == 26 || addr == 28 || addr == 29):
			d.nextRX = d.regs[0][addr] << 6
		case d.page == 1 && (addr == 30 || addr == 31 || addr == 29 || addr == 23 || addr == 24 || addr == 21 || addr == 20 || addr == 13):
			d.nextRX = d.regs[1][addr] << 6
		case d.page == 1 && addr == 22:
			d.nextRX = d.regs[1][22] << 6
		default:
			return fmt.Errorf("unsupported Iota read page %d register %d", d.page, addr)
		}
		return nil
	}
	if addr == 1 {
		switch val {
		case 0:
			// UCP0/UCP1 are write-one page selection strobes.
			return nil
		case 1:
			d.page = 0
		case 2:
			d.page = 1
		case 0x10:
			// Both original builds select the private trim page through the
			// gated TAP instruction. Only the observed trim latch is exposed.
			if d.regs[1][19] != 1 || d.regs[1][20] != 0x1b {
				return fmt.Errorf("Iota trim page is not enabled")
			}
			d.page = 4
		default:
			return fmt.Errorf("unsupported Iota page selection %#x", val)
		}
		d.regs[0][1] = val
		return nil
	}
	switch {
	case d.page == 1 && addr == 23:
		// TWL3025 SWRS021 sections 5.3.8 and 6.6: RSIMEN enables the
		// regulator, with a typical 0.2 ms turn-on. SIMRSU is read-only.
		ready := d.regs[1][23] & 4
		if val&2 == 0 {
			ready = 0
			d.simTurnOn = 0
		} else if d.regs[1][23]&2 == 0 {
			d.simTurnOn = 10_400
		}
		d.regs[1][23] = (val & 0xb) | ready
	case d.page == 0 && addr == 8:
		// AUXAFC2 holds the three high bits of the 13-bit AFC DAC input.
		d.regs[0][8] = val & 7
	case d.page == 0 && addr == 7:
		d.regs[0][7] = val
	case d.page == 0 && addr == 13:
		d.adcBuffer = val & 0xff
	case d.page == 0 && addr == 15:
		// The serial conversion request writes VBATREG; data is ignored.
		d.startADC()
	case d.page == 0 && addr >= 16 && addr <= 22:
		// The ADC owns these result registers. A serial write does not
		// replace a converted sample (SWRS021 section 5.3.2).
		return nil
	case d.page == 0 && addr == 30:
		// DEVSLP selects low-power regulator operation while the board
		// retains its state. DEVOFF requests a supply shutdown.
		if val&1 != 0 {
			return fmt.Errorf("Iota voltage regulator transition requested %#x", val&3)
		}
		d.regs[0][30] = val & 2
	case d.page == 4 && addr == 30:
		d.testTrim = val
	case d.page == 1 && addr == 19:
		d.regs[1][19] = val & 1 // TAPCTRL.WRTEN
	case d.page == 1 && addr == 20:
		if d.regs[1][19] != 0 {
			d.regs[1][20] = val & 0x3f
		}
	case d.page == 0 && (addr == 12 || addr == 26 || addr == 28 || addr == 29):
		switch addr {
		case 26:
			val &= 0x2e // ADC, charger and power key events
		case 28:
			val &= 0x1fb // battery/temperature dividers
		case 29:
			val &= 0xff // battery charging control
		}
		d.regs[0][addr] = val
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
		if d.enabled&(1<<4) == 0 {
			d.adcRemaining = 0
			d.regs[0][24] = 0
		}
	case d.page == 1 && addr == 21:
		// AFCCTLADD holds AFCBYP and AFCCK[1:0] (TI SWRS021, section 5.3.5.3).
		d.regs[1][addr] = val & 7
	case d.page == 1 && addr == 22:
		// In bypass mode the serial port owns the eight AFC output bits.
		if d.regs[1][21]&4 != 0 {
			d.regs[1][22] = val & 0xff
		}
	case d.page == 1 && (addr == 30 || addr == 31 || addr == 29 || addr == 24 || addr == 13):
		d.regs[1][addr] = val
	default:
		return fmt.Errorf("unsupported Iota write page %d register %d value %#x", d.page, addr, val)
	}
	return nil
}

func (d *IotaSPI) advanceSIM(ticks uint64) {
	if d.simTurnOn == 0 {
		return
	}
	if ticks < d.simTurnOn {
		d.simTurnOn -= ticks
		return
	}
	d.simTurnOn = 0
	d.regs[1][23] |= 4
}

// The SIM data shifters require both regulator readiness and SIMLEN.
func (d *IotaSPI) simPowered() bool { return d.regs[1][23]&0xe == 0xe }

// SWRS021 sections 4.6 and 5.3.2: each request copies the buffered
// channel selection to the active sequence. The results are read over SPI.
func (d *IotaSPI) startADC() {
	if d.enabled&(1<<4) == 0 || d.adcRemaining != 0 {
		return
	}
	d.regs[0][13] = d.adcBuffer
	channels := bits.OnesCount16(d.adcBuffer)
	if channels != 0 {
		// 24.5 us per channel at 1 MHz, expressed in 52 MHz MCU cycles.
		d.adcRemaining = uint64(channels) * 1274
		d.regs[0][24] = 1
	}
}

func (d *IotaSPI) writeTSP(word byte) {
	start := word&0x02 != 0
	if start && !d.tspADC {
		d.startADC()
	}
	d.tspADC = start
}

func (d *IotaSPI) advanceADC(ticks uint64) {
	if d.adcRemaining == 0 {
		return
	}
	if ticks < d.adcRemaining {
		d.adcRemaining -= ticks
		return
	}
	d.adcRemaining = 0
	d.regs[0][24] = 0
	if d.regs[0][13]&1 != 0 {
		d.regs[0][15] = 0
		if d.regs[0][28]&1 != 0 { // BCICTL1.MESBAT enables the divider
			// A fitted 4.0 V battery at 6.836 mV per count.
			d.regs[0][15] = 585
		}
	}
	d.regs[0][27] |= 1 << 5 // ADCEND
}

func (d *IotaSPI) interruptPending() bool {
	return d.regs[0][27]&^d.regs[0][26] != 0
}
