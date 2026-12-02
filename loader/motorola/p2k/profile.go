package p2k

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const C350G090474RProfileID = "motorola.c350.c350-g-09.04.74r"

// Deprecated: use C350G090474RProfileID. The old name came from the enclosing archive.
const C350R312ULSG090474RProfileID = C350G090474RProfileID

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
	HeaderSize   int64
	SectionCount int
}

func (p BuildProfile) validate() error {
	if p.ID == "" || p.Family == "" || p.Manufacturer == "" || p.Model == "" || p.Build == "" ||
		p.SourceSize <= 0 || p.HeaderSize <= 0 || p.SectionCount <= 0 || len(p.SourceSHA256) != 64 {
		return fmt.Errorf("Motorola firmware profile identity is incomplete")
	}
	if _, err := hex.DecodeString(p.SourceSHA256); err != nil || p.SourceSHA256 != strings.ToLower(p.SourceSHA256) {
		return fmt.Errorf("Motorola firmware profile %q has an invalid SHA-256", p.ID)
	}
	if p.Family != FamilyP2KSHX {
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
			profile.SourceSHA256 == pkg.SourceSHA256 && profile.HeaderSize == pkg.HeaderSize &&
			profile.SectionCount == len(pkg.Sections) {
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
		ID:           C350G090474RProfileID,
		Family:       FamilyP2KSHX,
		Manufacturer: "Motorola",
		Model:        "C350",
		Build:        "C350_G_09.04.74R",
		SourceSize:   13_553_378,
		SourceSHA256: "3d0863bdb2e0b178513a8bcc0ff2a3d62c21b45a11f1768697b8f83b65bca598",
		HeaderSize:   8_172,
		SectionCount: 4,
	})
	if err != nil {
		panic(err)
	}
	return registry
}
