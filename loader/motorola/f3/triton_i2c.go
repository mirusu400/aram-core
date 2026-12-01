package f3

import (
	"fmt"
	"math/bits"

	"github.com/mirusu400/aram-core/system"
)

const tritonI2CBase uint32 = 0xffffc800

const (
	i2cNACK        = 1 << 1
	i2cAccessReady = 1 << 2
	i2cRXReady     = 1 << 3
	i2cTXReady     = 1 << 4
	i2cBusBusy     = 1 << 12
	i2cSingleByte  = 1 << 15

	i2cStart    = 1 << 0
	i2cStop     = 1 << 1
	i2cTransmit = 1 << 9
	i2cMaster   = 1 << 10
	i2cEnable   = 1 << 15
)

// The LoCosto ABB bus has halfword-spaced registers. DATA transfers two
// little-endian bytes per access, or one if CNT has a single byte remaining.
// For field semantics see TI's I2C controller reference SPRU681B, chapter 2.
type tritonI2C struct {
	config                 [16]uint16
	status, count, control uint16
	active, needsPointer   bool
	chip                   triton
}

func mapTritonI2C(bus *system.Bus) (*tritonI2C, error) {
	d := new(tritonI2C)
	d.Reset()
	return d, bus.MapMMIO("triton-i2c", tritonI2CBase, 0x20, d)
}

func (d *tritonI2C) Reset() error {
	*d = tritonI2C{}
	d.chip.reset()
	d.config[0x16/2] = 0x3ff
	return nil
}

func (d *tritonI2C) Read(off uint32, width system.Width) (uint32, error) {
	if width != system.Width16 {
		return 0, fmt.Errorf("I2C read width %d at %#x", width, off)
	}
	switch off {
	case 0x02, 0x0a, 0x14, 0x16, 0x18, 0x1a, 0x1c:
		return uint32(d.config[off/2]), nil
	case 0x04:
		return uint32(d.status), nil
	case 0x06:
		pending := d.status & d.config[1] & 0x1f
		if pending == 0 {
			return 0, nil
		}
		i := bits.TrailingZeros16(pending)
		d.status &^= 1 << i
		if 1<<i == i2cAccessReady {
			d.status &^= i2cSingleByte
		}
		return uint32(i + 1), nil
	case 0x0c:
		return uint32(d.count), nil
	case 0x0e:
		return d.readData()
	case 0x12:
		return uint32(d.control), nil
	case 0x1e:
		test := d.config[0x1e/2]
		if test&0xb000 == 0xb000 {
			// Pin-test mode drives SDAO/SCLO; released lines are pulled up.
			return uint32(test | (test&5)<<1), nil
		}
		if d.status&i2cBusBusy != 0 {
			return uint32(test | 2), nil
		} // SCL held between words
		return uint32(test | 0xa), nil
	}
	return 0, fmt.Errorf("unmodeled I2C read at %#x", off)
}

func (d *tritonI2C) Write(off uint32, width system.Width, value uint32) error {
	if width != system.Width16 {
		return fmt.Errorf("I2C write width %d at %#x", width, off)
	}
	v := uint16(value)
	switch off {
	case 0x02:
		d.config[1] = v & 0x1f
	case 0x04:
		// Clearing ready after draining a word reasserts it if more bytes
		// are available. BB reflects line ownership rather than a W1C IRQ.
		d.status &^= v & (i2cNACK | i2cAccessReady | i2cRXReady | i2cTXReady)
		if d.active {
			d.setReady()
		}
	case 0x0a:
		if v != 0 {
			return fmt.Errorf("unmodeled I2C DMA configuration %#x", v)
		}
	case 0x0c:
		d.count, d.config[0x0c/2] = v, v
	case 0x0e:
		return d.writeData(v)
	case 0x12:
		return d.writeControl(v)
	case 0x14, 0x16:
		d.config[off/2] = v & 0x3ff
	case 0x18, 0x1a, 0x1c:
		d.config[off/2] = v & 0xff
	case 0x1e:
		if v&0x8000 != 0 && v&0x3000 != 0x3000 {
			return fmt.Errorf("unmodeled I2C test mode %#x", v)
		}
		d.config[off/2] = v & 0xf005
	default:
		return fmt.Errorf("unmodeled I2C write at %#x", off)
	}
	return nil
}

func (d *tritonI2C) writeControl(v uint16) error {
	if v&i2cEnable == 0 {
		d.control, d.status, d.active = 0, 0, false
		return nil
	}
	if v & ^uint16(i2cEnable|i2cMaster|i2cTransmit|i2cStart|i2cStop) != 0 {
		return fmt.Errorf("unmodeled I2C control %#x", v)
	}
	if v&i2cStart != 0 && (v&i2cMaster == 0 || d.count == 0 || d.active) {
		return fmt.Errorf("invalid I2C start %#x with count %d", v, d.count)
	}
	d.control = v &^ i2cStart
	if v&i2cStart == 0 {
		if v&i2cStop != 0 && !d.active {
			d.releaseBus()
		}
		return nil
	}
	if d.config[0x16/2] != 0x2d {
		d.active, d.status = false, i2cNACK|i2cAccessReady
		d.control &^= i2cStop | i2cMaster
		return nil
	}
	d.active, d.needsPointer = true, true
	d.status = i2cBusBusy
	d.setReady()
	return nil
}

func (d *tritonI2C) setReady() {
	if d.control&i2cTransmit != 0 {
		d.status |= i2cTXReady
	} else {
		d.status |= i2cRXReady
	}
}

func (d *tritonI2C) finishWord() {
	if d.count > 0 {
		d.setReady()
		return
	}
	d.active = false
	d.status = i2cBusBusy | i2cAccessReady
	d.control &^= i2cMaster
	if d.control&i2cStop != 0 {
		d.releaseBus()
	}
}

func (d *tritonI2C) releaseBus() {
	d.status &^= i2cBusBusy
	d.control &^= i2cStop | i2cMaster
	d.count = d.config[0x0c/2]
}

func (d *tritonI2C) writeData(v uint16) error {
	if !d.active || d.control&i2cTransmit == 0 {
		return fmt.Errorf("I2C DATA write outside transmit")
	}
	for i := 0; i < 2 && d.count != 0; i++ {
		b := byte(v >> (8 * i))
		if d.needsPointer {
			d.chip.pointer, d.needsPointer = b, false
		} else if err := d.chip.put(b); err != nil {
			return err
		}
		d.count--
	}
	d.finishWord()
	return nil
}

func (d *tritonI2C) readData() (uint32, error) {
	if !d.active || d.control&i2cTransmit != 0 {
		return 0, fmt.Errorf("I2C DATA read outside receive")
	}
	var v uint32
	single := d.count == 1
	for i := 0; i < 2 && d.count != 0; i++ {
		b, err := d.chip.get()
		if err != nil {
			return 0, err
		}
		v |= uint32(b) << (8 * i)
		d.count--
	}
	d.finishWord()
	if single {
		d.status |= i2cSingleByte
	}
	return v, nil
}
