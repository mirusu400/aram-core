package calypso

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"

	"github.com/mirusu400/aram-core/system"
)

// NOR models the C139 top-boot and C155 bottom-boot parallel flash devices.
// The private array survives a guest reset. Program and erase complete
// synchronously. Read-identifier commands affect only the addressed partition.
type NOR struct {
	factory       []byte
	mediaIdentity string
	array         []byte
	unlocked      map[uint32]bool
	idAddressMask uint32
	partitionSize uint32
	parts         []norPartition
}

type norPartition struct {
	status   byte
	readMode byte
	setup    byte
}

const norReady = 0x80

func NewNOR(image []byte) (*NOR, error) {
	if len(image) != 4<<20 {
		return nil, fmt.Errorf("C139 top-boot flash requires a 4 MiB image")
	}
	return newNOR(image, 4<<20), nil
}

// NewW30B models the Intel 28F640W30 bottom-parameter x16 flash. Sixteen independent
// 512 KiB partitions permit array reads while another partition reports status.
func NewW30B(image []byte) (*NOR, error) {
	if len(image) != 8<<20 {
		return nil, fmt.Errorf("Intel 28F640W30B requires an 8 MiB image")
	}
	return newNOR(image, 512<<10), nil
}

// NewV60sNOR selects the identifier decode exercised by the 8610 board. The
// retail driver probes both 0x400000 and 0x540000. Bit 18 of the byte address
// is mirrored in its ID window. Array data, locks and erases use the full address.
// The physical flash package on this board has not been independently identified.
func NewV60sNOR(image []byte) (*NOR, error) {
	chip, err := NewW30B(image)
	if err != nil {
		return nil, err
	}
	chip.idAddressMask = 0x40000
	return chip, nil
}

func newNOR(image []byte, partitionSize uint32) *NOR {
	n := &NOR{
		factory: bytes.Clone(image), array: bytes.Clone(image),
		mediaIdentity: fmt.Sprintf("%x", sha256.Sum256(image)),
		partitionSize: partitionSize, parts: make([]norPartition, len(image)/int(partitionSize)),
	}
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
	if part.readMode == 0x90 {
		word, err := n.identifier(offset &^ 1)
		if err != nil {
			return 0, err
		}
		switch width {
		case system.Width8:
			return uint32(byte(word >> (8 * (offset & 1)))), nil
		case system.Width16:
			return uint32(word), nil
		default:
			high, err := n.identifier(offset + 2)
			return uint32(word) | uint32(high)<<16, err
		}
	}
	if part.readMode == 0x70 {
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

// Both device identifier planes use x16 word offsets. Intel C3 table 6 uses
// block-relative locations. W30 table 20 uses partition-relative locations
// for the device and protection registers and block-relative lock status.
func (n *NOR) identifier(offset uint32) (uint16, error) {
	block, _ := n.block(offset)
	if offset == block+4 {
		if n.unlocked[block] {
			return 0, nil
		}
		return 1, nil
	}
	base := block
	device := uint16(0x88c4)
	if len(n.parts) > 1 {
		base = offset / n.partitionSize * n.partitionSize
		device = 0x8855
	}
	switch ((offset - base) &^ n.idAddressMask) / 2 {
	case 0:
		return 0x89, nil
	case 1:
		return device, nil
	case 0x80:
		return 0xfffe, nil // factory segment locked, user segment unlocked
	case 0x85, 0x86, 0x87, 0x88:
		return 0xffff, nil // unprogrammed user segment
	default:
		return 0, fmt.Errorf("unavailable NOR identifier word at %#x", offset)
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
			// On W30, ones in a program word inhibit the pulse for those
			// cells (Intel W30 section 11.1). FDI uses this for byte writes.
			if len(n.parts) == 1 && uint16(value)&^old != 0 {
				part.status |= 0x10
				break
			}
			binary.LittleEndian.PutUint16(n.array[offset:], old&uint16(value))
		}
		part.setup, part.readMode = 0, 0x70
		return nil
	}
	switch command {
	case 0xff:
		part.readMode = 0
	case 0x70:
		part.readMode = 0x70
	case 0x90:
		part.readMode = 0x90
	case 0x50:
		part.status = norReady
	case 0x60, 0x20, 0x40:
		part.setup = command
	case 0x10:
		part.setup = 0x40
	case 0xb0, 0xd0:
		// A suspend or resume received after a synchronous W30 operation has
		// finished leaves the ready partition in its current mode.
		if len(n.parts) == 1 {
			return fmt.Errorf("unsupported NOR command %#x", command)
		}
	case 0xaa, 0x55:
		// Stock firmware probes for writable RAM using alternating patterns.
		// W30 table 31 leaves the partition output unchanged on an illegal
		// first command in Ready. This also applies while reading IDs.
		if len(n.parts) == 1 {
			return fmt.Errorf("unsupported NOR command %#x", command)
		}
	default:
		return fmt.Errorf("unsupported NOR command %#x", command)
	}
	return nil
}

// Size is the capacity of the physical chip, including provisioned filesystem blocks.
func (n *NOR) Size() uint32 { return uint32(len(n.array)) }

// Serialize only changed 8 KiB blocks. Keep XIP fetches on the flat fast path.
const mediaBlockSize = 0x2000

func (n *NOR) SaveMedia() ([]byte, error) {
	overlay, err := system.NewCOWFlash(bytes.NewReader(n.factory), mediaBlockSize, n.mediaIdentity)
	if err != nil {
		return nil, err
	}
	for offset := 0; offset < len(n.array); offset += mediaBlockSize {
		block := n.array[offset : offset+mediaBlockSize]
		if bytes.Equal(block, n.factory[offset:offset+mediaBlockSize]) {
			continue
		}
		if err := overlay.EraseBlock(uint32(offset / mediaBlockSize)); err != nil {
			return nil, err
		}
		if err := overlay.ProgramAt(block, int64(offset)); err != nil {
			return nil, err
		}
	}
	return overlay.SaveState()
}

// WithMedia validates an overlay against the exact factory flash contents and
// creates a fresh chip without changing the running device on error.
func (n *NOR) WithMedia(state []byte) (*NOR, error) {
	overlay, err := system.NewCOWFlash(bytes.NewReader(n.factory), mediaBlockSize, n.mediaIdentity)
	if err != nil {
		return nil, err
	}
	if err = overlay.LoadState(state); err != nil {
		return nil, err
	}
	next := &NOR{
		factory: n.factory, mediaIdentity: n.mediaIdentity, idAddressMask: n.idAddressMask,
		partitionSize: n.partitionSize, parts: make([]norPartition, len(n.parts)), array: make([]byte, len(n.array)),
	}
	if _, err = overlay.ReadAt(next.array, 0); err != nil {
		return nil, err
	}
	next.Reset()
	return next, nil
}
