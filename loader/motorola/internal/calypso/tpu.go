package calypso

import (
	"fmt"
	"github.com/mirusu400/aram-core/system"
)

// The Calypso TPU exposes a control port and the MCU's page of a double
// buffered 512-halfword scenario memory (CAL207 section 27).
type tpu struct {
	qbit                              uint16
	tsp                               [12]byte
	tx                                uint32
	control, irqMask, offset, synchro uint16
	page                              int
	ram                               [2][512]uint16
}

type tpuPort struct {
	unit    *tpu
	iota    *IotaSPI
	program bool
}

func mapTPU(bus *system.Bus, clock *BootClock) error {
	d := &tpu{control: 0x81}
	clock.tpu = d
	if err := bus.MapMMIO("tpu", 0xffff1000, 0x22, &tpuPort{unit: d, iota: clock.iota}); err != nil {
		return err
	}
	return bus.MapMMIO("tpu-program", 0xffff9000, 0x800, &tpuPort{unit: d, program: true})
}

func (p *tpuPort) Reset() error { *p.unit = tpu{control: 0x81}; return nil }
func (p *tpuPort) Read(off uint32, w system.Width) (uint32, error) {
	d := p.unit
	if w != system.Width16 {
		return 0, fmt.Errorf("unsupported TPU width %d", w)
	}
	if p.program {
		if d.control&0x40 == 0 {
			return 0, fmt.Errorf("TPU program read not enabled")
		}
		return uint32(d.ram[d.page^1][(off>>1)&511]), nil
	}
	switch off {
	case 0:
		return uint32(d.control) | uint32(d.page<<1), nil
	case 2:
		return uint32(d.irqMask), nil
	case 4:
		return 3, nil // no frame interrupt has been delivered
	case 12:
		return uint32(d.offset), nil
	case 14:
		return uint32(d.synchro), nil
	}
	return 0, fmt.Errorf("unknown TPU register %#x", off)
}
func (p *tpuPort) Write(off uint32, w system.Width, v uint32) error {
	d := p.unit
	if w != system.Width16 {
		return fmt.Errorf("unsupported TPU width %d", w)
	}
	if p.program {
		d.ram[d.page^1][(off>>1)&511] = uint16(v)
		return nil
	}
	switch off {
	case 0:
		d.control = uint16(v) & 0xcD1
		if v&1 != 0 {
			d.page = 0
			d.offset = 0
			d.synchro = 0
		}
		if v&4 != 0 && v&1 == 0 {
			next := d.page ^ 1
			for _, op := range d.ram[next] {
				operand := op & 0x1fff
				switch op >> 13 {
				case 0:
					d.page = next
					return nil // SLEEP clears enable
				case 1:
					d.qbit = operand % 5000
				case 4:
					addr := operand & 31
					data := byte(operand >> 5)
					if addr >= uint16(len(d.tsp)) || addr == 8 {
						return fmt.Errorf("unsupported TPU MOVE register %d", addr)
					}
					if addr == 1 && data&1 != 0 {
						return fmt.Errorf("TSP receive transfer requires an attached device")
					}
					d.tsp[addr] = data
					if addr == 1 && data&2 != 0 {
						d.tx = uint32(d.tsp[4])<<24 | uint32(d.tsp[3])<<16 | uint32(d.tsp[2])<<8 | uint32(d.tsp[5])
						// Both Compal boards connect the 7-bit Iota TSP to TSPEN0.
						if d.tsp[0] == 6 {
							p.iota.writeTSP(d.tsp[4])
						}
						d.tsp[1] &^= 2
					}
				case 5:
					d.qbit = (d.qbit + operand) % 5000
				case 2:
					d.offset = operand
				case 3:
					d.synchro = operand
				default:
					return fmt.Errorf("unsupported TPU scenario instruction %#x", op)
				}
			}
			return fmt.Errorf("unterminated TPU scenario")
		}
	case 2:
		d.irqMask = uint16(v) & 0xf
	default:
		return fmt.Errorf("unknown TPU register %#x", off)
	}
	return nil
}
