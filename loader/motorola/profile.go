package motorola

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const C139E861001ProfileID = "motorola.c139.e86.1.0.01"

var (
	ErrUnknownBuild   = errors.New("unknown Motorola firmware build")
	ErrAmbiguousBuild = errors.New("ambiguous Motorola firmware build")
)

type BuildProfile struct {
	ID           string
	Family       string
	Manufacturer string
	Model        string
	Build        string
	SourceSize   int64
	SourceSHA256 string
	EntryAddress uint32
}

func (p BuildProfile) validate() error {
	if p.ID == "" || p.Family == "" || p.Manufacturer == "" || p.Model == "" || p.Build == "" ||
		p.SourceSize <= 0 || len(p.SourceSHA256) != 64 {
		return fmt.Errorf("Motorola firmware profile identity is incomplete")
	}
	if _, err := hex.DecodeString(p.SourceSHA256); err != nil || p.SourceSHA256 != strings.ToLower(p.SourceSHA256) {
		return fmt.Errorf("Motorola firmware profile %q has an invalid SHA-256", p.ID)
	}
	if p.Family != FamilySRecord {
		return fmt.Errorf("Motorola firmware profile %q has unsupported family %q", p.ID, p.Family)
	}
	return nil
}

type Registry struct{ profiles []BuildProfile }

func NewRegistry(profiles ...BuildProfile) (Registry, error) {
	seen := make(map[string]struct{}, len(profiles))
	for _, profile := range profiles {
		if err := profile.validate(); err != nil {
			return Registry{}, err
		}
		if _, ok := seen[profile.ID]; ok {
			return Registry{}, fmt.Errorf("duplicate Motorola firmware profile %q", profile.ID)
		}
		seen[profile.ID] = struct{}{}
	}
	return Registry{profiles: append([]BuildProfile(nil), profiles...)}, nil
}

func (r Registry) Match(pkg Package) (BuildProfile, error) {
	var matches []BuildProfile
	for _, profile := range r.profiles {
		if profile.Family == pkg.Family && profile.SourceSize == pkg.SourceSize &&
			profile.SourceSHA256 == pkg.SourceSHA256 && profile.EntryAddress == pkg.EntryAddress {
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
		ID:           C139E861001ProfileID,
		Family:       FamilySRecord,
		Manufacturer: "Motorola",
		Model:        "C139",
		Build:        "E86.1.0.01",
		SourceSize:   6_356_866,
		SourceSHA256: "e098254e9d24159ada6f64feb9760b2c027dfacf1d29dc0dc77df5768b0ca64f",
		EntryAddress: 0,
	})
	if err != nil {
		panic(err)
	}
	return registry
}
