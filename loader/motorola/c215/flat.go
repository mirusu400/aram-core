// Package c215 recognizes exact Motorola C215 flat firmware images without
// retaining host paths or copying proprietary image bytes into core state.
package c215

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
)

const (
	// FamilyFlatARMQCOM describes the observed file layout, not a physical flash
	// mapping or a complete Qualcomm board model.
	FamilyFlatARMQCOM = "flat-arm-qcom-v1"

	qcomMarkerOffset = 0x20
	headerSize       = qcomMarkerOffset + 4
)

var (
	ErrNotFlatImage   = errors.New("not a flat ARM QCOM image")
	ErrPackageChanged = errors.New("firmware package changed after inspection")
)

// Package contains privacy-safe structural evidence from a single flat image.
// EntryOffset is a file-relative logical address derived from the original ARM
// reset branch. It is not evidence of the device's physical flash alias.
type Package struct {
	Family            string
	PieceIndex        int
	Size              int64
	SHA256            string
	ResetVectorOffset uint32
	ResetInstruction  uint32
	EntryOffset       uint32
}

// Inspect recognizes the bounded ARM-vector/QCOM header used by the supported
// flat-image family. Product identity is assigned only by exact Registry.Match.
func Inspect(set firmwareset.Set) (Package, error) {
	if set.Len() != 1 {
		return Package{}, fmt.Errorf("inspect Motorola flat image: piece count %d: %w", set.Len(), ErrNotFlatImage)
	}
	piece, err := set.Piece(0)
	if err != nil {
		return Package{}, err
	}
	if piece.Size() < headerSize || piece.Size() > int64(^uint32(0)) {
		return Package{}, fmt.Errorf("inspect Motorola flat image: size %d: %w", piece.Size(), ErrNotFlatImage)
	}

	var header [headerSize]byte
	if _, err := piece.ReadAt(header[:], 0); err != nil {
		return Package{}, fmt.Errorf("inspect Motorola flat image header: %w", err)
	}
	if string(header[qcomMarkerOffset:]) != "QCOM" {
		return Package{}, fmt.Errorf("inspect Motorola flat image: QCOM marker missing: %w", ErrNotFlatImage)
	}
	instruction := binary.LittleEndian.Uint32(header[:4])
	entry, err := decodeARMBranch(instruction, 0)
	if err != nil || uint64(entry)+4 > uint64(piece.Size()) {
		return Package{}, fmt.Errorf("inspect Motorola flat image: invalid reset branch: %w", ErrNotFlatImage)
	}

	return Package{
		Family:            FamilyFlatARMQCOM,
		PieceIndex:        piece.Index(),
		Size:              piece.Size(),
		SHA256:            piece.SHA256(),
		ResetVectorOffset: 0,
		ResetInstruction:  instruction,
		EntryOffset:       entry,
	}, nil
}

func decodeARMBranch(instruction, address uint32) (uint32, error) {
	// Require B with condition AL. BL and conditional branches have different
	// reset semantics and are deliberately not generalized here.
	if instruction&0xff000000 != 0xea000000 {
		return 0, fmt.Errorf("instruction 0x%08x is not an unconditional ARM B", instruction)
	}
	imm24 := int32(instruction & 0x00ffffff)
	if imm24&0x00800000 != 0 {
		imm24 |= ^int32(0x00ffffff)
	}
	target := int64(address) + 8 + int64(imm24<<2)
	if target < 0 || target > 0xffffffff || target&3 != 0 {
		return 0, fmt.Errorf("ARM branch target is outside the flat address space")
	}
	return uint32(target), nil
}

// Image is an exact-profile, random-access view of a flat image. Addresses are
// normalized logical addresses; no physical flash or RAM map is implied.
type Image struct {
	ProfileID          string
	Manufacturer       string
	Model              string
	Build              string
	Size               uint32
	SHA256             string
	BaseAddress        uint32
	ResetVectorAddress uint32
	ResetInstruction   uint32
	EntryAddress       uint32
	EntryMode          cpu.Mode
	piece              firmwareset.Piece
}

// ReadAt reads original image bytes by normalized logical address and rejects
// every range outside the exact source that NewSet hashed.
func (i Image) ReadAt(destination []byte, address uint32) (int, error) {
	if address < i.BaseAddress {
		return 0, io.ErrUnexpectedEOF
	}
	offset := uint64(address - i.BaseAddress)
	if offset > uint64(i.Size) || uint64(len(destination)) > uint64(i.Size)-offset {
		return 0, io.ErrUnexpectedEOF
	}
	return i.piece.ReadAt(destination, int64(offset))
}
