package v60s

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const V60S020F05ProfileID = "motorola.v60s.8610-02.0f.05"

var (
	ErrUnknownBuild   = errors.New("unknown Motorola V60s firmware build")
	ErrAmbiguousBuild = errors.New("ambiguous Motorola V60s firmware build")
)

// BuildProfile binds product identity and a normalized JTAG mapping exclusively
// to an exact content digest. The mapping is not a physical-flash-address claim.
type BuildProfile struct {
	ID             string
	Family         string
	Manufacturer   string
	Model          string
	Build          string
	PieceSHA256    string
	Size           int64
	MappingAddress uint32
	ResetAddress   uint32
	ResetTarget    uint32
}

func (p BuildProfile) validate() error {
	if strings.TrimSpace(p.ID) == "" || p.Family != FamilyFlatJTAG ||
		strings.TrimSpace(p.Manufacturer) == "" || strings.TrimSpace(p.Model) == "" ||
		strings.TrimSpace(p.Build) == "" {
		return fmt.Errorf("Motorola V60s firmware profile identity is incomplete")
	}
	digest, err := hex.DecodeString(p.PieceSHA256)
	if err != nil || len(digest) != 32 {
		return fmt.Errorf("Motorola V60s firmware profile %q has invalid SHA-256", p.ID)
	}
	if p.Size < minFlatJTAGBytes || p.Size > maxFlatJTAGBytes || p.Size%4 != 0 {
		return fmt.Errorf("Motorola V60s firmware profile %q has invalid size", p.ID)
	}
	if p.ResetAddress < p.MappingAddress || uint64(p.ResetAddress) >= uint64(p.MappingAddress)+uint64(p.Size) || p.ResetAddress&3 != 0 {
		return fmt.Errorf("Motorola V60s firmware profile %q has invalid reset address", p.ID)
	}
	if p.ResetTarget < p.MappingAddress || uint64(p.ResetTarget) >= uint64(p.MappingAddress)+uint64(p.Size) || p.ResetTarget&3 != 0 {
		return fmt.Errorf("Motorola V60s firmware profile %q has invalid reset target", p.ID)
	}
	return nil
}

type Registry struct{ profiles []BuildProfile }

func NewRegistry(profiles ...BuildProfile) (Registry, error) {
	result := Registry{profiles: make([]BuildProfile, len(profiles))}
	ids := make(map[string]struct{}, len(profiles))
	for index, profile := range profiles {
		if err := profile.validate(); err != nil {
			return Registry{}, err
		}
		if _, exists := ids[profile.ID]; exists {
			return Registry{}, fmt.Errorf("duplicate Motorola V60s firmware profile %q", profile.ID)
		}
		ids[profile.ID] = struct{}{}
		profile.PieceSHA256 = strings.ToLower(profile.PieceSHA256)
		result.profiles[index] = profile
	}
	return result, nil
}

func (r Registry) Match(pkg Package) (BuildProfile, error) {
	var matches []BuildProfile
	for _, profile := range r.profiles {
		if profile.Family == pkg.Family && profile.Size == pkg.Piece.Size &&
			strings.EqualFold(profile.PieceSHA256, pkg.Piece.SHA256) {
			matches = append(matches, profile)
		}
	}
	switch len(matches) {
	case 0:
		return BuildProfile{}, ErrUnknownBuild
	case 1:
		return matches[0], nil
	default:
		return BuildProfile{}, fmt.Errorf("%w: %d profiles", ErrAmbiguousBuild, len(matches))
	}
}

func BuiltinRegistry() Registry {
	registry, err := NewRegistry(BuildProfile{
		ID:             V60S020F05ProfileID,
		Family:         FamilyFlatJTAG,
		Manufacturer:   "Motorola",
		Model:          "V60s",
		Build:          "8610_02.0F.05",
		PieceSHA256:    "3f166b4f8ad9f52d9328d92f82382e795fcc6b03ca8c1bca101d91331d8e5b6a",
		Size:           8 << 20,
		MappingAddress: 0,
		ResetAddress:   0,
		ResetTarget:    0x124,
	})
	if err != nil {
		panic(err)
	}
	return registry
}
