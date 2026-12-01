package f3

import (
	"fmt"
	"github.com/mirusu400/aram-core/system"
)

// LoCosto keyboard controller with all matrix switches released. No keypad
// event is pending, and the row inputs are held high by their pull-ups.
type locoKeypad struct {
	ctrl, enable, columns uint16
	timers                [3]uint16
}

func (k *locoKeypad) Reset() error {
	*k = locoKeypad{ctrl: 0x1f, enable: 7, columns: 0x1f}
	return nil
}
func (k *locoKeypad) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 0:
		return uint32(k.ctrl), nil
	case 8, 10:
		return 0, nil // interrupt status and self-clearing acknowledgement
	case 12:
		return uint32(k.enable), nil
	case 14:
		return 0, nil // idle scanner, TI BSP KBR_STATE_MACHINE_STATUS
	case 16:
		return 0x1f, nil // five pulled-up row inputs
	case 18:
		return uint32(k.columns), nil
	case 20, 22, 24:
		return 0, nil // full-key-code registers, one means pressed
	}
	return 0, fmt.Errorf("unsupported keyboard read at %#x", off)
}
func (k *locoKeypad) Write(off uint32, w system.Width, v uint32) error {
	if w != system.Width16 {
		return system.ErrInvalidWidth
	}
	switch off {
	case 0:
		k.ctrl = uint16(v) & 0x1ff
	case 2, 4, 6:
		k.timers[off/2-1] = uint16(v)
	case 10: // W1C. No key or timeout event was raised.
	case 12:
		k.enable = uint16(v) & 7
	case 18:
		k.columns = uint16(v) & 31
	default:
		return fmt.Errorf("unsupported keyboard write at %#x", off)
	}
	return nil
}
