package calypso

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// NOR models the x16 Intel C3-compatible top-boot flash on the C139.
// The private array survives a guest reset. Program and erase complete
// synchronously. Only the read-array and status read modes are implemented.
type NOR struct {
	array      []byte
	unlocked   map[uint32]bool
	status     byte
	readStatus bool
	setup      byte
}

const norReady = 0x80

func NewNOR(image []byte) (*NOR, error) {
	if len(image) != 4<<20 {
		return nil, fmt.Errorf("C139 top-boot flash requires a 4 MiB image")
	}
	n := &NOR{array: bytes.Clone(image)}
	n.Reset()
	return n, nil
}

func (n *NOR) Reset() error {
	n.unlocked = make(map[uint32]bool)
	n.status, n.readStatus, n.setup = norReady, false, 0
	return nil
}

func (n *NOR) Read(offset uint32, width system.Width) (uint32, error) {
	if width != system.Width8 && width != system.Width16 && width != system.Width32 {
		return 0, system.ErrInvalidWidth
	}
	if uint64(offset)+uint64(width) > uint64(len(n.array)) || offset%uint32(width) != 0 {
		return 0, fmt.Errorf("invalid NOR read offset %#x", offset)
	}
	if n.readStatus {
		// The status word is presented on DQ7:0 of each x16 bus cycle.
		switch {
		case width == system.Width32:
			return uint32(n.status) * 0x10001, nil
		case offset&1 != 0:
			return 0, nil
		default:
			return uint32(n.status), nil
		}
	}
	switch width {
	case system.Width8:
		return uint32(n.array[offset]), nil
	case system.Width16:
		return uint32(binary.LittleEndian.Uint16(n.array[offset:])), nil
	default:
		return binary.LittleEndian.Uint32(n.array[offset:]), nil
	}
}

// The top 64 KiB contains eight 8 KiB parameter blocks. Other blocks are 64 KiB.
func (n *NOR) block(offset uint32) (base, size uint32) {
	size = 0x10000
	if offset >= uint32(len(n.array))-size {
		size = 0x2000
	}
	return offset &^ (size - 1), size
}

func (n *NOR) Write(offset uint32, width system.Width, value uint32) error {
	// The parameter-block routine issues command bytes on DQ7:0.
	// Array programming still takes a complete x16 data cycle.
	if width != system.Width16 && (width != system.Width8 || n.setup == 0x40) {
		return system.ErrInvalidWidth
	}
	if offset&1 != 0 || offset >= uint32(len(n.array)) {
		return fmt.Errorf("invalid NOR write offset %#x", offset)
	}
	base, size := n.block(offset)
	command := byte(value)
	if n.setup != 0 {
		switch n.setup {
		case 0x60:
			switch command {
			case 0xd0:
				n.unlocked[base] = true
			case 0x01:
				delete(n.unlocked, base)
			default:
				return fmt.Errorf("unsupported NOR block lock confirmation %#x", command)
			}
		case 0x20:
			if command != 0xd0 {
				n.status |= 0x30
				break
			}
			if !n.unlocked[base] {
				n.status |= 0x22
				break
			}
			for i := range n.array[base : base+size] {
				n.array[base+uint32(i)] = 0xff
			}
		case 0x40:
			if !n.unlocked[base] {
				n.status |= 0x12
				break
			}
			old := binary.LittleEndian.Uint16(n.array[offset:])
			if uint16(value)&^old != 0 {
				n.status |= 0x10
				break
			}
			binary.LittleEndian.PutUint16(n.array[offset:], uint16(value))
		}
		n.setup, n.readStatus = 0, true
		return nil
	}
	switch command {
	case 0xff:
		n.readStatus = false
	case 0x70:
		n.readStatus = true
	case 0x50:
		n.status = norReady
	case 0x60, 0x20, 0x40:
		n.setup = command
	case 0x10:
		n.setup = 0x40
	default:
		return fmt.Errorf("unsupported NOR command %#x", command)
	}
	return nil
}
