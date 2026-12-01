package calypso

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// NOR models the C139 top-boot and C155 bottom-boot parallel flash devices.
// The private array survives a guest reset. Program and erase complete
// synchronously. Only the read-array and status read modes are implemented.
type NOR struct {
	array         []byte
	unlocked      map[uint32]bool
	partitionSize uint32
	parts         []norPartition
}

type norPartition struct {
	status     byte
	readStatus bool
	setup      byte
}

const norReady = 0x80

func NewNOR(image []byte) (*NOR, error) {
	if len(image) != 4<<20 {
		return nil, fmt.Errorf("C139 top-boot flash requires a 4 MiB image")
	}
	return newNOR(image, 4<<20), nil
}

// NewC155NOR models the Intel W30 on the Compal E99 board. Sixteen independent
// 512 KiB partitions permit array reads while another partition reports status.
func NewC155NOR(image []byte) (*NOR, error) {
	if len(image) != 8<<20 {
		return nil, fmt.Errorf("C155 W30 flash requires an 8 MiB image")
	}
	return newNOR(image, 512<<10), nil
}
func newNOR(image []byte, partitionSize uint32) *NOR {
	n := &NOR{array: bytes.Clone(image), partitionSize: partitionSize, parts: make([]norPartition, len(image)/int(partitionSize))}
	n.Reset()
	return n
}

func (n *NOR) Reset() error {
	n.unlocked = make(map[uint32]bool)
	for i := range n.parts {
		n.parts[i] = norPartition{status: norReady}
	}
	return nil
}

func (n *NOR) Read(offset uint32, width system.Width) (uint32, error) {
	if width != system.Width8 && width != system.Width16 && width != system.Width32 {
		return 0, system.ErrInvalidWidth
	}
	if uint64(offset)+uint64(width) > uint64(len(n.array)) || offset%uint32(width) != 0 {
		return 0, fmt.Errorf("invalid NOR read offset %#x", offset)
	}
	part := &n.parts[offset/n.partitionSize]
	if part.readStatus {
		// The status word is presented on DQ7:0 of each x16 bus cycle.
		switch {
		case width == system.Width32:
			return uint32(part.status) * 0x10001, nil
		case offset&1 != 0:
			return 0, nil
		default:
			return uint32(part.status), nil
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

// Parameter blocks occupy the top 64 KiB of the C139 and the bottom 64 KiB of the C155.
func (n *NOR) block(offset uint32) (base, size uint32) {
	size = 0x10000
	if len(n.parts) == 1 && offset >= uint32(len(n.array))-size || len(n.parts) > 1 && offset < size {
		size = 0x2000
	}
	return offset &^ (size - 1), size
}

func (n *NOR) Write(offset uint32, width system.Width, value uint32) error {
	// The parameter-block routine issues command bytes on DQ7:0.
	// Array programming still takes a complete x16 data cycle.
	if width != system.Width16 && (width != system.Width8) {
		return system.ErrInvalidWidth
	}
	if offset&1 != 0 || offset >= uint32(len(n.array)) {
		return fmt.Errorf("invalid NOR write offset %#x", offset)
	}
	part := &n.parts[offset/n.partitionSize]
	if width == system.Width8 && part.setup == 0x40 {
		return system.ErrInvalidWidth
	}
	base, size := n.block(offset)
	command := byte(value)
	if part.setup != 0 {
		switch part.setup {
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
				part.status |= 0x30
				break
			}
			if !n.unlocked[base] {
				part.status |= 0x22
				break
			}
			for i := range n.array[base : base+size] {
				n.array[base+uint32(i)] = 0xff
			}
		case 0x40:
			if !n.unlocked[base] {
				part.status |= 0x12
				break
			}
			old := binary.LittleEndian.Uint16(n.array[offset:])
			if uint16(value)&^old != 0 {
				part.status |= 0x10
				break
			}
			binary.LittleEndian.PutUint16(n.array[offset:], uint16(value))
		}
		part.setup, part.readStatus = 0, true
		return nil
	}
	switch command {
	case 0xff:
		part.readStatus = false
	case 0x70:
		part.readStatus = true
	case 0x50:
		part.status = norReady
	case 0x60, 0x20, 0x40:
		part.setup = command
	case 0x10:
		part.setup = 0x40
	default:
		return fmt.Errorf("unsupported NOR command %#x", command)
	}
	return nil
}
