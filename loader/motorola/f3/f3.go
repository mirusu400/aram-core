// Package f3 parses the bounded two-piece Motorola F3 download set.
//
// Recognition and normalization do not imply complete platform support. The
// package exposes only addresses and instruction behavior evidenced by the
// original bytes; it does not synthesize a boot ROM or device responses.
package f3

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/mirusu400/aram-core/firmwareset"
)

const (
	Family = "motorola-f3-two-piece-v1"

	CodeSize     int64 = 0x180000
	ResourceSize int64 = 0x32000

	CodeLoadAddress   uint32 = 0x06080000
	ResetAddress      uint32 = CodeLoadAddress
	ResetBranchTarget uint32 = CodeLoadAddress + 0x98
)

var (
	ErrNotF3          = errors.New("not a Motorola F3 firmware set")
	ErrDuplicateRole  = errors.New("duplicate Motorola F3 firmware role")
	ErrIncompleteSet  = errors.New("incomplete Motorola F3 firmware set")
	ErrUnknownBuild   = errors.New("unknown Motorola F3 firmware build")
	ErrAmbiguousBuild = errors.New("ambiguous Motorola F3 firmware build")
)

type Role string

const (
	RoleCode     Role = "code"
	RoleResource Role = "resource"
)

var requiredRoles = [...]Role{RoleCode, RoleResource}

type FormatError struct {
	Role   Role
	Piece  int
	Offset int64
	Reason string
	Err    error
}

func (e *FormatError) Error() string {
	role := string(e.Role)
	if role == "" {
		role = "unknown"
	}
	return fmt.Sprintf("Motorola F3 %s piece %d at offset 0x%x: %s", role, e.Piece, e.Offset, e.Reason)
}

func (e *FormatError) Unwrap() error { return e.Err }

type ResetVector struct {
	LoadAddress      uint32
	ResetAddress     uint32
	FirstInstruction uint32
	BranchTarget     uint32
}

type Piece struct {
	Index  int
	Size   int64
	SHA256 string
}

type Package struct {
	Family string
	Pieces map[Role]Piece
	Reset  ResetVector
}

func (p Package) Complete() bool {
	if p.Family != Family || len(p.Pieces) != len(requiredRoles) {
		return false
	}
	for _, role := range requiredRoles {
		if _, ok := p.Pieces[role]; !ok {
			return false
		}
	}
	return true
}

func (p Package) MissingRoles() []Role {
	var missing []Role
	for _, role := range requiredRoles {
		if _, ok := p.Pieces[role]; !ok {
			missing = append(missing, role)
		}
	}
	return missing
}

// Inspect classifies exactly two bounded pieces without using host filenames.
func Inspect(set firmwareset.Set) (Package, error) {
	if set.Len() != len(requiredRoles) {
		return Package{}, fmt.Errorf("%w: got %d pieces, want %d", ErrIncompleteSet, set.Len(), len(requiredRoles))
	}

	pkg := Package{Family: Family, Pieces: make(map[Role]Piece, len(requiredRoles))}
	for index := 0; index < set.Len(); index++ {
		piece, err := set.Piece(index)
		if err != nil {
			return Package{}, err
		}

		var role Role
		switch piece.Size() {
		case CodeSize:
			role = RoleCode
			pkg.Reset, err = inspectCode(piece)
		case ResourceSize:
			role = RoleResource
			err = inspectResource(piece)
		default:
			err = &FormatError{
				Piece: index, Offset: 0,
				Reason: fmt.Sprintf("unsupported piece size 0x%x", piece.Size()),
				Err:    ErrNotF3,
			}
		}
		if err != nil {
			return Package{}, err
		}
		if previous, ok := pkg.Pieces[role]; ok {
			return Package{}, fmt.Errorf("%w %q at pieces %d and %d", ErrDuplicateRole, role, previous.Index, index)
		}
		pkg.Pieces[role] = Piece{Index: index, Size: piece.Size(), SHA256: piece.SHA256()}
	}
	if !pkg.Complete() {
		return Package{}, fmt.Errorf("%w: missing roles %v", ErrIncompleteSet, pkg.MissingRoles())
	}
	return pkg, nil
}

func inspectCode(piece firmwareset.Piece) (ResetVector, error) {
	const headerSize = 0x40
	header := make([]byte, headerSize)
	if _, err := piece.ReadAt(header, 0); err != nil {
		return ResetVector{}, &FormatError{Role: RoleCode, Piece: piece.Index(), Offset: 0, Reason: "read reset vectors", Err: err}
	}

	instruction := binary.LittleEndian.Uint32(header[0:4])
	target, ok := decodeARMBranch(ResetAddress, instruction)
	if !ok {
		return ResetVector{}, &FormatError{
			Role: RoleCode, Piece: piece.Index(), Offset: 0,
			Reason: fmt.Sprintf("reset word 0x%08x is not an unconditional ARM branch", instruction),
			Err:    ErrNotF3,
		}
	}
	if target < CodeLoadAddress || uint64(target) >= uint64(CodeLoadAddress)+uint64(piece.Size()) {
		return ResetVector{}, &FormatError{
			Role: RoleCode, Piece: piece.Index(), Offset: 0,
			Reason: fmt.Sprintf("reset branch target 0x%08x is outside code image", target),
			Err:    ErrNotF3,
		}
	}

	for offset := 8; offset <= 0x20; offset += 4 {
		if got := binary.LittleEndian.Uint32(header[offset : offset+4]); got != 0xe59ff014 {
			return ResetVector{}, &FormatError{
				Role: RoleCode, Piece: piece.Index(), Offset: int64(offset),
				Reason: fmt.Sprintf("vector instruction is 0x%08x, want LDR pc, [pc, #0x14]", got),
				Err:    ErrNotF3,
			}
		}
	}
	if got := binary.LittleEndian.Uint32(header[0x24:0x28]); got != CodeLoadAddress+0x40 {
		return ResetVector{}, &FormatError{
			Role: RoleCode, Piece: piece.Index(), Offset: 0x24,
			Reason: fmt.Sprintf("first vector target is 0x%08x, want 0x%08x", got, CodeLoadAddress+0x40),
			Err:    ErrNotF3,
		}
	}
	for offset := 0x24; offset < headerSize; offset += 4 {
		address := binary.LittleEndian.Uint32(header[offset : offset+4])
		if address&3 != 0 || address < CodeLoadAddress || uint64(address) >= uint64(CodeLoadAddress)+uint64(piece.Size()) {
			return ResetVector{}, &FormatError{
				Role: RoleCode, Piece: piece.Index(), Offset: int64(offset),
				Reason: fmt.Sprintf("vector target 0x%08x is not an aligned code address", address),
				Err:    ErrNotF3,
			}
		}
	}
	return ResetVector{
		LoadAddress: CodeLoadAddress, ResetAddress: ResetAddress,
		FirstInstruction: instruction, BranchTarget: target,
	}, nil
}

func inspectResource(piece firmwareset.Piece) error {
	header := make([]byte, 14)
	if _, err := piece.ReadAt(header, 0); err != nil {
		return &FormatError{Role: RoleResource, Piece: piece.Index(), Offset: 0, Reason: "read resource header", Err: err}
	}
	if !bytes.Equal(header[0:4], []byte{0x01, 0x0d, 0x01, 0x0c}) {
		return &FormatError{Role: RoleResource, Piece: piece.Index(), Offset: 0, Reason: "missing first resource marker", Err: ErrNotF3}
	}
	if !bytes.Equal(header[10:14], []byte{0x03, 0x0d, 0x03, 0x0c}) {
		return &FormatError{Role: RoleResource, Piece: piece.Index(), Offset: 10, Reason: "missing second resource marker", Err: ErrNotF3}
	}
	return nil
}

func decodeARMBranch(address, instruction uint32) (uint32, bool) {
	if instruction&0xff000000 != 0xea000000 {
		return 0, false
	}
	immediate := int32(instruction & 0x00ffffff)
	if immediate&0x00800000 != 0 {
		immediate |= ^int32(0x00ffffff)
	}
	delta := int64(immediate) << 2
	target := int64(address) + 8 + delta
	if target < 0 || target >= 1<<32 || target&3 != 0 {
		return 0, false
	}
	return uint32(target), true
}
