package f3

import (
	"fmt"

	"github.com/mirusu400/aram-core/loader/motorola/internal/calypso"
	"github.com/mirusu400/aram-core/system"
)

// LoCosto uses the TI UART register banks with a 16-bit address stride,
// plus wrapper registers for reset, wake events and interface clocks.
type locoUART struct {
	core            *calypso.UART
	sysc, wake, mdr byte
}

func (u *locoUART) Reset() error {
	u.sysc, u.wake, u.mdr = 0, 0x7f, 7
	return u.core.Reset()
}
func (u *locoUART) Read(off uint32, w system.Width) (uint32, error) {
	if w != system.Width8 || off&1 != 0 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 0x10:
		return uint32(u.mdr), nil
	case 0x2a:
		return uint32(u.sysc), nil
	case 0x2c:
		return 1, nil // module reset completes synchronously
	case 0x2e:
		return uint32(u.wake), nil
	}
	return u.core.Read(off/2, w)
}
func (u *locoUART) Write(off uint32, w system.Width, v uint32) error {
	if w != system.Width8 || off&1 != 0 {
		return system.ErrInvalidWidth
	}
	switch off {
	case 0x10:
		switch v {
		case 0, 3, 7:
			u.mdr = byte(v)
			// In the polled transmitter, 13x and 16x differ only in baud rate.
			if v == 3 {
				v = 0
			}
		default:
			return fmt.Errorf("unmodeled LoCosto UART mode %#x", v)
		}
	case 0x2a:
		if v&2 != 0 {
			if err := u.Reset(); err != nil {
				return err
			}
		}
		u.sysc = byte(v) & 0x1d
		return nil
	case 0x2e:
		u.wake = byte(v) & 0x7f
		return nil
	}
	return u.core.Write(off/2, w, v)
}
func mapLoCostoUART(bus *system.Bus) error {
	u := &locoUART{core: calypso.NewUART()}
	if err := u.Reset(); err != nil {
		return err
	}
	return bus.MapMMIO("locosto-uart1", 0xffff7000, 0x30, u)
}
