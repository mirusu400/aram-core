package f3

import (
	"fmt"
	"github.com/mirusu400/aram-core/system"
)

// SWPU092J section 14.2.2: the 13 MHz source is divided by 14, then by
// 256 in watchdog mode. The board clock uses a 52 MHz timebase.
const watchdogTicksPerCount = 4 * 14 * 256

type locoWatchdog struct {
	active, keyed bool
	ticks         uint64
	lastFeed      uint16
}

func (w *locoWatchdog) Reset() error {
	*w = locoWatchdog{active: true, lastFeed: 0xffff, ticks: 65536 * watchdogTicksPerCount}
	return nil
}
func (w *locoWatchdog) Advance(t uint64) error {
	if !w.active {
		return nil
	}
	if t >= w.ticks {
		w.ticks = 0
		return fmt.Errorf("LoCosto watchdog asserted MPU reset")
	}
	w.ticks -= t
	return nil
}
func (w *locoWatchdog) Read(off uint32, width system.Width) (uint32, error) {
	if width != system.Width16 {
		return 0, system.ErrInvalidWidth
	}
	switch off {
	case 2:
		if w.active && w.ticks != 0 {
			return uint32((w.ticks - 1) / watchdogTicksPerCount), nil
		}
		return uint32(w.lastFeed), nil
	case 4:
		if w.active {
			return 0x8000, nil
		}
		return 0, nil
	}
	return 0, fmt.Errorf("unsupported watchdog read at %#x", off)
}
func (w *locoWatchdog) Write(off uint32, width system.Width, v uint32) error {
	if width != system.Width16 {
		return system.ErrInvalidWidth
	}
	switch off {
	case 2:
		if !w.active {
			w.lastFeed = uint16(v)
			return nil
		}
		if uint16(v) == w.lastFeed {
			return nil // A repeated value does not refresh the running counter.
		}
		w.lastFeed = uint16(v)
		w.ticks = (uint64(v) + 1) * watchdogTicksPerCount
	case 4:
		if w.keyed {
			w.keyed = false
			if v != 0xa0 {
				return fmt.Errorf("invalid watchdog disable sequence asserted MPU reset")
			}
			if w.active && w.ticks != 0 {
				w.lastFeed = uint16((w.ticks - 1) / watchdogTicksPerCount)
			}
			w.active = false
			return nil
		}
		switch v {
		case 0xf5:
			w.keyed = true
		case 0x8000:
			if !w.active {
				return w.Reset()
			}
		default:
			return fmt.Errorf("unsupported watchdog mode %#x", v)
		}
	default:
		return fmt.Errorf("unsupported watchdog write at %#x", off)
	}
	return nil
}
