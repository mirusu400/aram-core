package calypso

import "fmt"

// C155 programs its boot score for SMAF timebase 02 (4 ms). The score
// FIFO carries delta times followed by mobile-standard channel messages.
// Track end (FF 2F 00) and refill are reported in the IRQ status register.
// This models guest-visible sequencing; it does not synthesize audio.
const scoreTickCycles = 52_000 * 4

type melodySequence struct {
	data    []byte
	at      uint64 // virtual time of the last consumed event
	playing bool
	status  byte
}

func (s *melodySequence) advance(now uint64, threshold int) error {
	for s.playing {
		delta, used, err := scoreInteger(s.data)
		if err != nil || used == 0 {
			return err
		}
		due := s.at + delta*scoreTickCycles
		if now < due || len(s.data) <= used {
			return nil
		}
		rest := s.data[used:]
		var size int
		end := false
		switch rest[0] >> 4 {
		case 0xc: // program change
			size = 2
		case 0xb: // controller change
			size = 3
		case 0x9: // note, velocity and gate time
			if len(rest) < 4 {
				return nil
			}
			_, n, err := scoreInteger(rest[3:])
			if err != nil || n == 0 {
				return err
			}
			size = 3 + n
		case 0xf:
			if len(rest) < 3 {
				return nil
			}
			if rest[0] != 0xff || rest[1] != 0x2f || rest[2] != 0 {
				return fmt.Errorf("unsupported SPMA100 meta event % x", rest[:3])
			}
			size = 3
			end = true
		default:
			return fmt.Errorf("unsupported SPMA100 score event %#x", rest[0])
		}
		if len(rest) < size {
			return nil
		}
		before := len(s.data)
		s.data = rest[size:]
		s.at = due
		if before > threshold && len(s.data) <= threshold {
			s.status |= 0x80
		}
		if end {
			s.playing = false
			s.status |= 0x40
		}
	}
	return nil
}

// A zero length means the guest has supplied only a fragment of a VLQ.
func scoreInteger(data []byte) (uint64, int, error) {
	var value uint64
	for i, b := range data {
		value = value<<7 | uint64(b&0x7f)
		if b&0x80 == 0 {
			return value, i + 1, nil
		}
		if i == 3 {
			return 0, 0, fmt.Errorf("invalid SPMA100 score duration")
		}
	}
	return 0, 0, nil
}
