package f3

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/mirusu400/aram-core/firmwareset"
)

var ErrUnsupportedFirstInstruction = errors.New("unsupported Motorola F3 first instruction")

type Region struct {
	Role         Role
	SourceIndex  int
	SourceOffset uint64
	Size         uint64
	SHA256       string
	AddressKnown bool
	LoadAddress  uint32
	Executable   bool
}

type Layout struct {
	Family   string
	Profile  BuildProfile
	Code     Region
	Resource Region
	Reset    ResetVector
}

// Normalize verifies exact source identity and emits a path-free layout. The
// resource address is supplied by profiles with an independently verified
// download manifest.
func Normalize(set firmwareset.Set, pkg Package) (Layout, error) {
	return NormalizeWithRegistry(set, pkg, BuiltinRegistry())
}

func NormalizeWithRegistry(set firmwareset.Set, pkg Package, registry Registry) (Layout, error) {
	actual, err := Inspect(set)
	if err != nil {
		return Layout{}, err
	}
	if err := samePackage(pkg, actual); err != nil {
		return Layout{}, err
	}
	profile, err := registry.Match(actual)
	if err != nil {
		return Layout{}, err
	}
	if actual.Reset != profile.Reset {
		return Layout{}, fmt.Errorf("profile %q reset evidence does not match source bytes", profile.ID)
	}

	code := actual.Pieces[RoleCode]
	resource := actual.Pieces[RoleResource]
	return Layout{
		Family:  Family,
		Profile: profile,
		Code: Region{
			Role: RoleCode, SourceIndex: code.Index, Size: uint64(code.Size), SHA256: code.SHA256,
			AddressKnown: true, LoadAddress: profile.Reset.LoadAddress, Executable: true,
		},
		Resource: Region{
			Role: RoleResource, SourceIndex: resource.Index, Size: uint64(resource.Size), SHA256: resource.SHA256,
			AddressKnown: profile.ResourceLoadAddress != 0, LoadAddress: profile.ResourceLoadAddress,
		},
		Reset: profile.Reset,
	}, nil
}

func samePackage(given, actual Package) error {
	if given.Family != actual.Family || len(given.Pieces) != len(actual.Pieces) || given.Reset != actual.Reset {
		return fmt.Errorf("firmware package metadata does not match source set")
	}
	for _, role := range requiredRoles {
		if given.Pieces[role] != actual.Pieces[role] {
			return fmt.Errorf("firmware package %q metadata does not match source set", role)
		}
	}
	return nil
}

type ResetImage struct {
	ProfileID        string
	LoadAddress      uint32
	EntryAddress     uint32
	FirstInstruction uint32
	BranchTarget     uint32
	SHA256           string
	Bytes            []byte
}

// ReconstructResetImage returns the exact, unpatched code bytes mapped at the
// evidenced load address. It never restores a dump or injects control flow.
func ReconstructResetImage(set firmwareset.Set, pkg Package) (ResetImage, error) {
	return ReconstructResetImageWithRegistry(set, pkg, BuiltinRegistry())
}

func ReconstructResetImageWithRegistry(set firmwareset.Set, pkg Package, registry Registry) (ResetImage, error) {
	layout, err := NormalizeWithRegistry(set, pkg, registry)
	if err != nil {
		return ResetImage{}, err
	}
	bytes, err := readRegion(set, layout.Code)
	if err != nil {
		return ResetImage{}, err
	}
	return ResetImage{
		ProfileID: layout.Profile.ID, LoadAddress: layout.Code.LoadAddress,
		EntryAddress: layout.Reset.ResetAddress, FirstInstruction: layout.Reset.FirstInstruction,
		BranchTarget: layout.Reset.BranchTarget, SHA256: layout.Code.SHA256, Bytes: bytes,
	}, nil
}

func readRegion(set firmwareset.Set, region Region) ([]byte, error) {
	piece, err := set.Piece(region.SourceIndex)
	if err != nil {
		return nil, err
	}
	data := make([]byte, int(region.Size))
	if _, err = piece.ReadAt(data, int64(region.SourceOffset)); err != nil {
		return nil, fmt.Errorf("read F3 %s image: %w", region.Role, err)
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != region.SHA256 {
		return nil, fmt.Errorf("F3 %s image SHA-256 does not match exact piece identity", region.Role)
	}
	return data, nil
}

type InstructionBoundary struct {
	BeforePC    uint32
	Instruction uint32
	AfterPC     uint32
}

// StepFirstOriginalInstruction deterministically applies the ARM branch stored
// at reset. All later instructions are outside this loader boundary because the
// startup path reaches device registers whose semantics are not yet modeled.
func StepFirstOriginalInstruction(image ResetImage) (InstructionBoundary, error) {
	if len(image.Bytes) < 4 {
		return InstructionBoundary{}, fmt.Errorf("%w: reset image is truncated: %w", ErrUnsupportedFirstInstruction, io.ErrUnexpectedEOF)
	}
	if image.EntryAddress != image.LoadAddress {
		return InstructionBoundary{}, fmt.Errorf("%w: entry 0x%08x is not the first mapped word", ErrUnsupportedFirstInstruction, image.EntryAddress)
	}
	instruction := binary.LittleEndian.Uint32(image.Bytes[:4])
	if instruction != image.FirstInstruction {
		return InstructionBoundary{}, fmt.Errorf("%w: reset word 0x%08x does not match profile word 0x%08x", ErrUnsupportedFirstInstruction, instruction, image.FirstInstruction)
	}
	target, ok := decodeARMBranch(image.EntryAddress, instruction)
	if !ok || target != image.BranchTarget {
		return InstructionBoundary{}, fmt.Errorf("%w: reset word 0x%08x has unsupported target", ErrUnsupportedFirstInstruction, instruction)
	}
	return InstructionBoundary{BeforePC: image.EntryAddress, Instruction: instruction, AfterPC: target}, nil
}
