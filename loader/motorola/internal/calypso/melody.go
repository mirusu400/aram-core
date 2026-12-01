package calypso

import (
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// The C155 service schematic connects U10 (Sunplus SPMA100) to D0..D7
// on nCS2. GPIO 8 drives its A0 pin independently of the bus address.
type melodyPort struct {
	gpio   *registerBank
	index  byte
	config [256]byte
}

func (p *melodyPort) Reset() error {
	p.index = 0
	clear(p.config[:])
	return nil
}

func (p *melodyPort) Read(off uint32, width system.Width) (uint32, error) {
	if off != 0 || width != system.Width8 || p.gpio.values[2]&0x100 == 0 {
		return 0, fmt.Errorf("invalid SPMA100 data read")
	}
	if p.index == 0xd6 {
		// With the sequencer idle there are no FIFO or playback interrupts.
		return 0, nil
	}
	return 0, fmt.Errorf("unmodeled SPMA100 register read %#x", p.index)
}

func (p *melodyPort) Write(off uint32, width system.Width, val uint32) error {
	if off != 0 || width != system.Width16 {
		return fmt.Errorf("invalid SPMA100 write")
	}
	if p.gpio.values[2]&0x100 == 0 {
		p.index = byte(val)
		return nil
	}
	// Only the parallel-port setup and idle sequence from the C155 build
	// are modeled. Sound stream and sequencer commands require a sound core.
	if !validMelodySetup(p.index, byte(val)) {
		return fmt.Errorf("unmodeled SPMA100 write %#x = %#x", p.index, byte(val))
	}
	p.config[p.index] = byte(val)
	return nil
}

func validMelodySetup(index, value byte) bool {
	switch index {
	case 0xd6, 0xe2:
		return value <= 1
	case 0xe1:
		return value == 0xff
	case 0xe3, 0xe4, 0xe5, 0xe6:
		return value == 0
	case 0xf2:
		return value == 4
	}
	return false
}

func MapC155Melody(bus *system.Bus, clock *BootClock) error {
	return bus.MapMMIO("spma100", 0x01800000, 2, &melodyPort{gpio: clock.gpio})
}
