package f3

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

const f3FlashBase = 0x06000000
const f3FlashSize = 2 << 20

// M58WR016U is the top-parameter 16-Mbit x16 NOR shown on the F3 schematic.
// Each 4-Mbit bank has independent read mode while the command routine runs
// from SRAM. Fresh array bytes outside the two download regions are erased.
type bootFlash struct {
	data     []byte
	banks    [4]flashBank
	unlocked map[uint32]bool
}
type flashBank struct {
	mode    byte
	pending byte
	target  uint32
	status  byte
}

func newBootFlash() *bootFlash {
	f := &bootFlash{data: bytes.Repeat([]byte{0xff}, f3FlashSize)}
	f.Reset()
	return f
}

func (f *bootFlash) Reset() error {
	f.unlocked = make(map[uint32]bool)
	for i := range f.banks {
		f.banks[i] = flashBank{status: 0x80}
	}
	return nil
}
func flashBlock(addr uint32) (uint32, uint32) {
	size := uint32(64 << 10)
	if addr >= f3FlashSize-(64<<10) {
		size = 8 << 10
	}
	return addr &^ (size - 1), size
}

func (f *bootFlash) Read(off uint32, w system.Width) (uint32, error) {
	if w != 1 && w != 2 && w != 4 {
		return 0, system.ErrInvalidWidth
	}
	if uint64(off)+uint64(w) > uint64(len(f.data)) {
		return 0, fmt.Errorf("invalid F3 flash read address %#x", off)
	}
	var v uint32
	for i := uint32(0); i < uint32(w); i++ {
		addr := off + i
		bank := &f.banks[addr>>19]
		if bank.mode == 0 {
			v |= uint32(f.data[addr]) << (8 * i)
			continue
		}
		var word uint32
		switch bank.mode {
		case 0x70:
			word = uint32(bank.status)
		case 0x90:
			switch (addr & 0x7ffff) >> 1 {
			case 0:
				word = 0x0020
			case 1:
				word = 0x8823
			case 2:
				base, _ := flashBlock(addr)
				if !f.unlocked[base] {
					word = 1
				}
			case 0x80:
				// M58WR016KU electronic signature, table 8: the
				// factory number is locked; the user OTP is open.
				word = 0x0002
			case 0x81, 0x82, 0x83, 0x84:
				return 0, fmt.Errorf("M58WR factory device number is unavailable at signature word %#x", (addr&0x7ffff)>>1)

			case 7: // reserved word sampled by the multivendor probe
			default:
				return 0, fmt.Errorf("unknown M58WR signature word %#x", addr>>1)
			}
		case 0x98:
			// The guest queries the maximum buffered-program exponent.
			switch (addr & 0x7ffff) >> 1 {
			case 0x2a, 0x2b:
			case 0x10:
				word = 'Q'
			case 0x11:
				word = 'R'
			case 0x12:
				word = 'Y'
			case 0x13:
				word = 3
			case 0x27:
				word = 21
			default:
				return 0, fmt.Errorf("unknown M58WR CFI word %#x", addr>>1)
			}
		}
		v |= ((word >> (8 * (addr & 1))) & 0xff) << (8 * i)
	}
	return v, nil
}

func (f *bootFlash) Write(off uint32, w system.Width, v uint32) error {
	if w != 1 && w != 2 {
		return system.ErrInvalidWidth
	}
	if off&1 != 0 || uint64(off)+uint64(w) > uint64(len(f.data)) {
		return fmt.Errorf("invalid F3 flash write address %#x", off)
	}
	b := &f.banks[off>>19]
	cmd := byte(v)
	base, size := flashBlock(off)
	if b.pending != 0 {
		if b.pending == 0x40 && w != 2 {
			return system.ErrInvalidWidth
		}
		targetBase, _ := flashBlock(b.target)
		if base != targetBase {
			return fmt.Errorf("M58WR command confirmation in a different block")
		}
		if b.pending == 0x40 && off != b.target {
			return fmt.Errorf("M58WR program confirmation at a different word")
		}
		switch b.pending {
		case 0x60:
			switch cmd {
			case 0xd0:
				f.unlocked[base] = true
			case 1:
				delete(f.unlocked, base)
			default:
				return fmt.Errorf("invalid M58WR lock confirmation %#x", cmd)
			}
		case 0x20:
			switch {
			case cmd != 0xd0:
				b.status |= 0x30
			case !f.unlocked[base]:
				b.status |= 0x22
			default:
				for i := range f.data[base : base+size] {
					f.data[base+uint32(i)] = 0xff
				}
			}
		case 0x40:
			original := binary.LittleEndian.Uint16(f.data[off:])
			switch {
			case !f.unlocked[base]:
				b.status |= 0x12
			case uint16(v)&^original != 0:
				b.status |= 0x10
			default:
				binary.LittleEndian.PutUint16(f.data[off:], uint16(v))
			}
		}
		b.pending = 0
		b.mode = 0x70
		return nil
	}
	switch cmd {
	case 0xaa, 0x55: // Multivendor probe writes AMD unlock cycles on the ST bus.
		if !(cmd == 0xaa && off == 0xaaaa || cmd == 0x55 && (off&^1) == 0x5554) {
			return fmt.Errorf("unexpected M58WR probe address %#x", off)
		}
	case 0xff, 0xf0:
		b.mode = 0
	case 0x70, 0x90, 0x98:
		b.mode = cmd
	case 0x50:
		b.status = 0x80
	case 0x20, 0x40, 0x60:
		b.pending, b.target = cmd, off
	default:
		return fmt.Errorf("unimplemented M58WR command %#x", cmd)
	}
	return nil
}
