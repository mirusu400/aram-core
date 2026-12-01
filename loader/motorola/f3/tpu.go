package f3

import (
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

const tpuControlBase = 0xfffff000

type timingUnit struct {
	clock                       *locoClock
	irqMask                     uint16
	ctrl, offset, synchro, qbit uint16
	page                        int
	program                     [2][512]uint16
	tsp                         [32]uint8
}

func (t *timingUnit) Reset() error {
	*t = timingUnit{ctrl: 0x81, irqMask: 7, clock: t.clock}
	return nil
}

func (t *timingUnit) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 2:
		return uint32(t.irqMask), nil
	case 0:
		return uint32(t.ctrl) | uint32(t.page)<<1, nil
	case 0xc:
		return uint32(t.offset), nil
	case 0xe:
		return uint32(t.synchro), nil
	default:
		return 0, fmt.Errorf("unmodeled TPU register %#x", off)
	}
}

func (t *timingUnit) Write(off uint32, w system.Width, v uint32) error {
	if w != system.Width16 {
		return system.ErrInvalidWidth
	}
	if off == 2 && v&^7 == 0 {
		t.irqMask = uint16(v)
		return nil
	}
	if off != 0 || v&^0x487 != 0 {
		return fmt.Errorf("unmodeled TPU register %#x write %#x", off, v)
	}
	if v&1 != 0 {
		t.page = 0
	}
	if v&0x80 != 0 {
		clear(t.tsp[:])
	}
	t.ctrl = uint16(v) &^ 2 // PAGE identifies the sequencer's buffer.
	return nil
}

type tpuWindow struct{ unit *timingUnit }

func (w tpuWindow) Reset() error { return nil } // timingUnit owns both pages
func (w tpuWindow) Read(off uint32, width system.Width) (uint32, error) {
	return 0, fmt.Errorf("TPU program window is in MCU write-page mode")
}
func (w tpuWindow) Write(off uint32, width system.Width, value uint32) error {
	if width != system.Width16 || off&1 != 0 || off >= 1024 {
		return system.ErrInvalidWidth
	}
	w.unit.program[w.unit.page^1][off/2] = uint16(value)
	return nil
}

// run executes one supplied scenario in quarter-bit order. The functional
// model advances to each TPU deadline within this call. The board clock schedules
// periodic TDMA interrupts. SLEEP clears ENABLE until the MCU supplies a page.
func (t *timingUnit) run(bus cpu.MemoryBus) error {
	if t.ctrl&0x405 != 0x404 {
		return nil
	}
	t.page ^= 1
	if t.clock != nil && t.irqMask&2 == 0 {
		t.clock.edge |= 1 << 5
		if err := t.clock.signal(); err != nil {
			return err
		}
	}
	for pc, op := range t.program[t.page] {
		arg := op & 0x1fff
		switch op >> 13 {
		case 0: // SLEEP
			t.ctrl &^= 4
			return nil
		case 1: // AT
			if arg >= 5000 {
				return fmt.Errorf("TPU AT outside TDMA frame: %d", arg)
			}
			t.qbit = (t.offset + arg) % 5000
		case 2: // OFFSET
			t.offset = arg % 5000
		case 3: // SYNCHRO
			t.synchro = arg % 5000
			t.offset = t.synchro
		case 4: // MOVE
			reg, value := op&31, byte(op>>5)
			switch reg {
			case 1: // LoCosto OCP write strobe
				if value != 1 {
					return fmt.Errorf("unmodeled TPU OCP operation %#x", value)
				}
				addr := uint32(t.tsp[11])<<8 | uint32(t.tsp[10])
				data := [2]byte{t.tsp[4], t.tsp[5]}
				if err := bus.Write(0xffff0000+addr, data[:], cpu.PermissionWrite); err != nil {
					return fmt.Errorf("TPU word %d OCP write %#04x to %#04x: %w", pc, binary.LittleEndian.Uint16(data[:]), addr, err)
				}
			case 4, 5, 6, 7, 10, 11: // serial data, output and address latches
				t.tsp[reg] = value
			default:
				return fmt.Errorf("unmodeled TPU MOVE register %#x", reg)
			}
		case 5: // WAIT
			t.qbit = (t.qbit + arg) % 5000
		default:
			return fmt.Errorf("unmodeled TPU instruction %#04x", op)
		}
		t.qbit = (t.qbit + 1) % 5000
	}
	return fmt.Errorf("TPU reached the end of its scenario without SLEEP")
}

func mapTimingUnit(bus *system.Bus) (*timingUnit, error) {
	t := &timingUnit{}
	_ = t.Reset()
	if err := bus.MapMMIO("tpu-control", tpuControlBase, 0x10, t); err != nil {
		return nil, err
	}
	if err := bus.MapMMIO("tpu-program", 0xffff9000, 1024, tpuWindow{t}); err != nil {
		return nil, err
	}
	return t, nil
}
