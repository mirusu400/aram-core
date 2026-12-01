package calypso

import (
	"fmt"
	"github.com/mirusu400/aram-core/system"
)

// The C155 connects U10 (Sunplus SPMA100) to D0..D7 on nCS2 and drives
// its A0 pin separately with GPIO 8. Firmware polls IRQ flags at 0x2a5084.
type melodyPort struct {
	gpio   *registerBank
	clock  *BootClock
	index  byte
	config [256]byte
	song   melodySequence
}

func (p *melodyPort) Reset() error {
	p.index = 0
	clear(p.config[:])
	p.song = melodySequence{}
	return nil
}

func (p *melodyPort) Read(off uint32, width system.Width) (uint32, error) {
	if off != 0 || width != system.Width8 || p.gpio.values[2]&0x100 == 0 {
		return 0, fmt.Errorf("invalid SPMA100 data read")
	}
	switch p.index {
	case 0xd6:
		if p.song.playing {
			if err := p.song.advance(p.clock.elapsed, int(p.config[0xc6])); err != nil {
				return 0, err
			}
		}
		return uint32(p.song.status), nil
	case 0xd7, 0xd8:
		// The four PCM channels are idle until a sample is uploaded.
		return 0, nil
	case 0xda, 0xdb, 0xdc, 0xdd, 0xde, 0xdf:
		// Firmware reads back the two triplets at 0x2a3048.
		return uint32(p.config[p.index]), nil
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
	v := byte(val)
	switch p.index {
	case 0xc5:
		if len(p.song.data) >= 511 {
			return fmt.Errorf("SPMA100 score FIFO full")
		}
		p.song.data = append(p.song.data, v)
		return nil
	case 0xc8:
		// C155 0x2a515e stops and clears the FIFO before loading a score,
		// then starts it. 0x2a5106 combines stop and clear on track end.
		switch v {
		case 1:
			if p.config[0xc4] != 2 {
				return fmt.Errorf("unsupported SPMA100 timebase %#x", p.config[0xc4])
			}
			p.song.playing = true
			p.song.at = p.clock.elapsed
		case 2, 4, 6:
			if v&2 != 0 {
				p.song.playing = false
			}
			if v&4 != 0 {
				p.song = melodySequence{}
			}
		default:
			return fmt.Errorf("unmodeled SPMA100 sequencer command %#x", v)
		}
	case 0xd6:
		if v > 1 {
			return fmt.Errorf("unmodeled SPMA100 IRQ control %#x", v)
		}
		if v == 1 {
			p.song.status = 0
		}
	default:
		if !validMelodySetup(p.index, v) {
			return fmt.Errorf("unmodeled SPMA100 write %#x = %#x", p.index, v)
		}
	}
	p.config[p.index] = v
	return nil
}

// Control registers exercised by the original driver's power-up,
// clock/level programming and PCM reset. Other modes remain explicit errors.
func validMelodySetup(index, value byte) bool {
	switch index {
	case 0xc4, 0xe0:
		return value == 2
	case 0xc6:
		return value == 0xff
	case 0xd2, 0xd8, 0xe9:
		return value == 0
	case 0xd3, 0xd4:
		return value == 0xf
	case 0xda, 0xdb, 0xdc, 0xdd, 0xde, 0xdf:
		return true
	case 0xe1:
		return value == 0xff || value == 0x7e || value == 0x1e || value == 4 || value == 0
	case 0xe2:
		return value <= 1
	case 0xe3, 0xe4, 0xe5, 0xe6:
		return value <= 0x1f
	case 0xe7, 0xf3:
		return value == 0x22
	case 0xe8, 0xf4:
		return value == 9
	case 0xf2:
		return value == 0 || value == 4
	case 0xff:
		return value == 7
	}
	return false
}

func MapC155Melody(bus *system.Bus, clock *BootClock) error {
	return bus.MapMMIO("spma100", 0x01800000, 2, &melodyPort{gpio: clock.gpio, clock: clock})
}
