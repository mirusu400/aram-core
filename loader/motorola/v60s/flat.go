// Package v60s recognizes privacy-safe Motorola V60s flat JTAG images.
//
// The package deliberately does not use host filenames. Inputs are immutable,
// bounded firmwareset pieces and build identity is selected only by exact
// content hashes.
package v60s

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/mirusu400/aram-core/firmwareset"
)

const (
	FamilyFlatJTAG = "motorola-flat-jtag-v1"

	minFlatJTAGBytes = 4 << 10
	maxFlatJTAGBytes = 128 << 20
	armVectorBytes   = 8 * 4
)

var (
	ErrNotFlatJTAG    = errors.New("not a Motorola flat JTAG image")
	ErrAmbiguousImage = errors.New("ambiguous Motorola flat JTAG image")
	ErrInvalidLayout  = errors.New("invalid Motorola V60s JTAG layout")
)

// FormatError identifies a rejected byte range without retaining a host path.
type FormatError struct {
	Piece  int
	Offset int64
	Reason string
	Err    error
}

func (e *FormatError) Error() string {
	return fmt.Sprintf("Motorola firmware piece %d at 0x%x: %s: %v", e.Piece, e.Offset, e.Reason, e.Err)
}

func (e *FormatError) Unwrap() error { return e.Err }

// VectorTable records the reset branch and the exception-vector literal loads.
// LiteralAddresses are addresses in the flat image containing handler pointers;
// the pointed-to values are intentionally not interpreted as a board contract.
type VectorTable struct {
	ResetInstruction uint32
	ResetTarget      uint32
	LiteralAddresses [6]uint32
}

// Piece is the privacy-safe identity of the one flat JTAG image.
type Piece struct {
	Index  int
	Size   int64
	SHA256 string
}

// Package is a structurally recognized flat JTAG image. It does not by itself
// claim a known handset or build; Registry.Match performs that exact decision.
type Package struct {
	Family  string
	Piece   Piece
	Vectors VectorTable
}

// Inspect validates a single, flat, little-endian ARM exception vector table.
// Multiple pieces are rejected instead of guessing which one is the image.
func Inspect(set firmwareset.Set) (Package, error) {
	if set.Len() != 1 {
		if set.Len() > 1 {
			return Package{}, fmt.Errorf("%w: got %d pieces, want exactly one", ErrAmbiguousImage, set.Len())
		}
		return Package{}, ErrNotFlatJTAG
	}
	piece, err := set.Piece(0)
	if err != nil {
		return Package{}, err
	}
	vectors, err := inspectVectors(piece)
	if err != nil {
		return Package{}, err
	}
	return Package{
		Family:  FamilyFlatJTAG,
		Piece:   Piece{Index: piece.Index(), Size: piece.Size(), SHA256: piece.SHA256()},
		Vectors: vectors,
	}, nil
}

func inspectVectors(piece firmwareset.Piece) (VectorTable, error) {
	if piece.Size() < minFlatJTAGBytes || piece.Size() > maxFlatJTAGBytes || piece.Size()%4 != 0 {
		return VectorTable{}, formatError(piece, 0, "flat image size is outside the bounded, word-aligned range")
	}
	var encoded [armVectorBytes]byte
	if _, err := piece.ReadAt(encoded[:], 0); err != nil {
		return VectorTable{}, &FormatError{Piece: piece.Index(), Offset: 0, Reason: "read ARM vector table", Err: err}
	}
	var words [8]uint32
	for index := range words {
		words[index] = binary.LittleEndian.Uint32(encoded[index*4:])
	}
	resetTarget, ok := armBranchTarget(0, words[0])
	if !ok || int64(resetTarget) >= piece.Size() {
		return VectorTable{}, formatError(piece, 0, "reset vector is not an in-range unconditional ARM branch")
	}

	// IRQ/FIQ and the architected exception slots use LDR pc, [pc, #imm].
	// Slot 5 is the reserved vector and may contain a NOP or another instruction.
	indices := [...]int{1, 2, 3, 4, 6, 7}
	result := VectorTable{ResetInstruction: words[0], ResetTarget: resetTarget}
	for output, index := range indices {
		literalAddress, valid := armLiteralPCAddress(uint32(index*4), words[index])
		if !valid || int64(literalAddress)+4 > piece.Size() {
			return VectorTable{}, formatError(piece, int64(index*4), "exception vector is not an in-range ARM literal load")
		}
		result.LiteralAddresses[output] = literalAddress
	}
	return result, nil
}

func armBranchTarget(address, instruction uint32) (uint32, bool) {
	// AL B imm24. BL and conditional branches are not reset-vector evidence.
	if instruction&0xff000000 != 0xea000000 {
		return 0, false
	}
	displacement := int32(instruction & 0x00ffffff)
	if displacement&0x00800000 != 0 {
		displacement |= ^int32(0x00ffffff)
	}
	target := int64(address) + 8 + int64(displacement)*4
	if target < 0 || target > int64(^uint32(0)) || target&3 != 0 {
		return 0, false
	}
	return uint32(target), true
}

func armLiteralPCAddress(address, instruction uint32) (uint32, bool) {
	// AL LDR pc, [pc, +/-imm12] with pre-indexing and no writeback.
	if instruction&0xff7ff000 != 0xe51ff000 {
		return 0, false
	}
	base := int64(address) + 8
	offset := int64(instruction & 0xfff)
	if instruction&(1<<23) != 0 {
		base += offset
	} else {
		base -= offset
	}
	if base < 0 || base > int64(^uint32(0)) || base&3 != 0 {
		return 0, false
	}
	return uint32(base), true
}

func formatError(piece firmwareset.Piece, offset int64, reason string) error {
	return &FormatError{Piece: piece.Index(), Offset: offset, Reason: reason, Err: ErrNotFlatJTAG}
}

// JTAGImage is a normalized, bounded view of one exact flat JTAG mapping.
// ReadAt delegates to firmwareset.Piece, preserving its random-access bounds.
type JTAGImage struct {
	piece          firmwareset.Piece
	profile        BuildProfile
	mappingAddress uint32
	resetAddress   uint32
	resetTarget    uint32
}

func (i JTAGImage) Size() int64            { return i.piece.Size() }
func (i JTAGImage) Identity() string       { return i.profile.ID }
func (i JTAGImage) SHA256() string         { return i.piece.SHA256() }
func (i JTAGImage) MappingAddress() uint32 { return i.mappingAddress }
func (i JTAGImage) ResetAddress() uint32   { return i.resetAddress }
func (i JTAGImage) ResetTarget() uint32    { return i.resetTarget }
func (i JTAGImage) Profile() BuildProfile  { return i.profile }

func (i JTAGImage) ReadAt(destination []byte, offset int64) (int, error) {
	if offset < 0 {
		return 0, fmt.Errorf("JTAG image read offset 0x%x: %w", offset, ErrInvalidLayout)
	}
	if offset > i.piece.Size() {
		return 0, io.EOF
	}
	if len(destination) == 0 {
		return 0, nil
	}
	if offset >= i.piece.Size() {
		return 0, io.EOF
	}
	available := i.piece.Size() - offset
	if int64(len(destination)) > available {
		count, err := i.piece.ReadAt(destination[:int(available)], offset)
		if err != nil {
			return count, err
		}
		return count, io.EOF
	}
	return i.piece.ReadAt(destination, offset)
}

// Normalize revalidates package metadata against the immutable source and an
// exact profile before exposing its normalized image-relative reset mapping.
func Normalize(set firmwareset.Set, pkg Package, profile BuildProfile) (JTAGImage, error) {
	fresh, err := Inspect(set)
	if err != nil {
		return JTAGImage{}, err
	}
	if pkg != fresh {
		return JTAGImage{}, fmt.Errorf("%w: package metadata does not match source", ErrInvalidLayout)
	}
	if err := profile.validate(); err != nil {
		return JTAGImage{}, err
	}
	if profile.Family != pkg.Family || !strings.EqualFold(profile.PieceSHA256, pkg.Piece.SHA256) ||
		profile.Size != pkg.Piece.Size {
		return JTAGImage{}, fmt.Errorf("%w: profile does not match package", ErrUnknownBuild)
	}
	if profile.ResetAddress != profile.MappingAddress ||
		uint64(profile.MappingAddress)+uint64(pkg.Vectors.ResetTarget) != uint64(profile.ResetTarget) {
		return JTAGImage{}, fmt.Errorf("%w: reset mapping does not match vector evidence", ErrInvalidLayout)
	}
	if uint64(profile.MappingAddress)+uint64(profile.Size) > uint64(^uint32(0))+1 {
		return JTAGImage{}, fmt.Errorf("%w: JTAG mapping overflows guest address space", ErrInvalidLayout)
	}
	piece, err := set.Piece(pkg.Piece.Index)
	if err != nil {
		return JTAGImage{}, err
	}
	return JTAGImage{
		piece: piece, profile: profile,
		mappingAddress: profile.MappingAddress,
		resetAddress:   profile.ResetAddress,
		resetTarget:    profile.ResetTarget,
	}, nil
}
