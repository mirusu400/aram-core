package c215

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
)

const C2150321ProfileID = "motorola.c215.03.21"

var (
	ErrUnknownBuild   = errors.New("unknown Motorola firmware build")
	ErrInvalidProfile = errors.New("invalid Motorola firmware profile")
)

// Profile binds a product identity and logical flat-image geometry to an exact
// source hash. LoadAddress is a normalized file-address base, not a claim about
// the physical address driven by the handset at reset.
type Profile struct {
	ID                string
	Manufacturer      string
	Model             string
	Build             string
	Size              int64
	SHA256            string
	LoadAddress       uint32
	ResetVectorOffset uint32
}

func (p Profile) validate() error {
	if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Manufacturer) == "" ||
		strings.TrimSpace(p.Model) == "" || strings.TrimSpace(p.Build) == "" {
		return fmt.Errorf("%w: identity is incomplete", ErrInvalidProfile)
	}
	digest, err := hex.DecodeString(p.SHA256)
	if err != nil || len(digest) != 32 || p.SHA256 != strings.ToLower(p.SHA256) {
		return fmt.Errorf("%w: profile %q has invalid SHA-256", ErrInvalidProfile, p.ID)
	}
	if p.Size <= 0 || p.Size > int64(^uint32(0)) || uint64(p.LoadAddress)+uint64(p.Size) > 1<<32 {
		return fmt.Errorf("%w: profile %q has invalid image geometry", ErrInvalidProfile, p.ID)
	}
	if p.ResetVectorOffset&3 != 0 || uint64(p.ResetVectorOffset)+4 > uint64(p.Size) {
		return fmt.Errorf("%w: profile %q has invalid reset vector", ErrInvalidProfile, p.ID)
	}
	return nil
}

// Registry holds exact, reviewable identities for structurally recognized
// images. Profiles never match names, paths, partial hashes, or header strings.
type Registry struct {
	profiles []Profile
}

func NewRegistry(profiles ...Profile) (Registry, error) {
	copyProfiles := append([]Profile(nil), profiles...)
	seenIDs := make(map[string]struct{}, len(copyProfiles))
	seenImages := make(map[string]struct{}, len(copyProfiles))
	for _, profile := range copyProfiles {
		if err := profile.validate(); err != nil {
			return Registry{}, err
		}
		if _, ok := seenIDs[profile.ID]; ok {
			return Registry{}, fmt.Errorf("%w: duplicate ID %q", ErrInvalidProfile, profile.ID)
		}
		key := fmt.Sprintf("%d:%s", profile.Size, profile.SHA256)
		if _, ok := seenImages[key]; ok {
			return Registry{}, fmt.Errorf("%w: duplicate image identity", ErrInvalidProfile)
		}
		seenIDs[profile.ID] = struct{}{}
		seenImages[key] = struct{}{}
	}
	return Registry{profiles: copyProfiles}, nil
}

func (r Registry) Match(pkg Package) (Profile, error) {
	if pkg.Family != FamilyFlatARMQCOM {
		return Profile{}, fmt.Errorf("match Motorola profile: family %q: %w", pkg.Family, ErrUnknownBuild)
	}
	for _, profile := range r.profiles {
		if profile.Size == pkg.Size && profile.SHA256 == pkg.SHA256 {
			return profile, nil
		}
	}
	return Profile{}, fmt.Errorf("match Motorola profile: size %d sha256 %s: %w", pkg.Size, pkg.SHA256, ErrUnknownBuild)
}

func BuiltinRegistry() Registry {
	registry, err := NewRegistry(Profile{
		ID:                C2150321ProfileID,
		Manufacturer:      "Motorola",
		Model:             "C215",
		Build:             "03.21",
		Size:              5_838_480,
		SHA256:            "03c8cb25c849051f708f1af3a7db5f6fa3363a952a9620cd111a5c5a93dc50b1",
		LoadAddress:       0,
		ResetVectorOffset: 0,
	})
	if err != nil {
		panic(err)
	}
	return registry
}

func Normalize(set firmwareset.Set, pkg Package) (Image, error) {
	return NormalizeWithRegistry(set, pkg, BuiltinRegistry())
}

// NormalizeWithRegistry re-inspects the live source before applying an exact
// profile, preventing callers from pairing stale or fabricated package data
// with a different firmware set.
func NormalizeWithRegistry(set firmwareset.Set, pkg Package, registry Registry) (Image, error) {
	observed, err := Inspect(set)
	if err != nil {
		return Image{}, err
	}
	if observed != pkg {
		return Image{}, ErrPackageChanged
	}
	profile, err := registry.Match(pkg)
	if err != nil {
		return Image{}, err
	}
	if profile.ResetVectorOffset != pkg.ResetVectorOffset {
		return Image{}, fmt.Errorf("profile reset vector 0x%x does not match inspected vector 0x%x: %w", profile.ResetVectorOffset, pkg.ResetVectorOffset, ErrInvalidProfile)
	}
	entryAddress := uint64(profile.LoadAddress) + uint64(pkg.EntryOffset)
	if entryAddress+4 > uint64(profile.LoadAddress)+uint64(profile.Size) || entryAddress > 0xffffffff {
		return Image{}, fmt.Errorf("profile %q reset target is outside the image: %w", profile.ID, ErrInvalidProfile)
	}
	piece, err := set.Piece(pkg.PieceIndex)
	if err != nil {
		return Image{}, err
	}
	return Image{
		ProfileID:          profile.ID,
		Manufacturer:       profile.Manufacturer,
		Model:              profile.Model,
		Build:              profile.Build,
		Size:               uint32(profile.Size),
		SHA256:             profile.SHA256,
		BaseAddress:        profile.LoadAddress,
		ResetVectorAddress: profile.LoadAddress + profile.ResetVectorOffset,
		ResetInstruction:   pkg.ResetInstruction,
		EntryAddress:       uint32(entryAddress),
		EntryMode:          cpu.ModeARM,
		piece:              piece,
	}, nil
}
