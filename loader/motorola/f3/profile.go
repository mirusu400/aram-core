package f3

import (
	"encoding/hex"
	"fmt"
	"strings"
)

const R3T621153819RProfileID = "motorola.f3.r3t621-15.38.19r"

type BuildProfile struct {
	ID           string
	Family       string
	Manufacturer string
	Model        string
	Build        string
	PieceHashes  map[Role]string
	Reset        ResetVector
	// ResourceLoadAddress is the verified flash destination, or zero if unknown.
	ResourceLoadAddress uint32
}

func (p BuildProfile) validate() error {
	if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.Manufacturer) == "" ||
		strings.TrimSpace(p.Model) == "" || strings.TrimSpace(p.Build) == "" {
		return fmt.Errorf("firmware profile identity is incomplete")
	}
	if p.Family != Family {
		return fmt.Errorf("firmware profile %q has family %q, want %q", p.ID, p.Family, Family)
	}
	if len(p.PieceHashes) != len(requiredRoles) {
		return fmt.Errorf("firmware profile %q has %d piece hashes, want %d", p.ID, len(p.PieceHashes), len(requiredRoles))
	}
	for _, role := range requiredRoles {
		hash, ok := p.PieceHashes[role]
		if !ok {
			return fmt.Errorf("firmware profile %q is missing %q hash", p.ID, role)
		}
		if len(hash) != 64 || strings.ToLower(hash) != hash {
			return fmt.Errorf("firmware profile %q has invalid %q SHA-256", p.ID, role)
		}
		if _, err := hex.DecodeString(hash); err != nil {
			return fmt.Errorf("firmware profile %q has invalid %q SHA-256: %w", p.ID, role, err)
		}
	}
	if p.Reset.LoadAddress != CodeLoadAddress || p.Reset.ResetAddress != ResetAddress ||
		p.Reset.BranchTarget != ResetBranchTarget {
		return fmt.Errorf("firmware profile %q has unsupported reset geometry", p.ID)
	}
	if target, ok := decodeARMBranch(p.Reset.ResetAddress, p.Reset.FirstInstruction); !ok || target != p.Reset.BranchTarget {
		return fmt.Errorf("firmware profile %q has inconsistent first instruction", p.ID)
	}
	return nil
}

func cloneProfile(profile BuildProfile) BuildProfile {
	clone := profile
	clone.PieceHashes = make(map[Role]string, len(profile.PieceHashes))
	for role, hash := range profile.PieceHashes {
		clone.PieceHashes[role] = hash
	}
	return clone
}

type Registry struct {
	profiles []BuildProfile
}

func NewRegistry(profiles ...BuildProfile) (Registry, error) {
	registry := Registry{profiles: make([]BuildProfile, len(profiles))}
	seen := make(map[string]struct{}, len(profiles))
	for index, profile := range profiles {
		if err := profile.validate(); err != nil {
			return Registry{}, err
		}
		if _, duplicate := seen[profile.ID]; duplicate {
			return Registry{}, fmt.Errorf("duplicate Motorola F3 profile ID %q", profile.ID)
		}
		seen[profile.ID] = struct{}{}
		registry.profiles[index] = cloneProfile(profile)
	}
	return registry, nil
}

func (r Registry) Match(pkg Package) (BuildProfile, error) {
	if !pkg.Complete() {
		return BuildProfile{}, ErrIncompleteSet
	}
	var matches []BuildProfile
	for _, profile := range r.profiles {
		if profile.Family != pkg.Family {
			continue
		}
		matched := true
		for _, role := range requiredRoles {
			if pkg.Pieces[role].SHA256 != profile.PieceHashes[role] {
				matched = false
				break
			}
		}
		if matched {
			matches = append(matches, profile)
		}
	}
	if len(matches) == 0 {
		return BuildProfile{}, ErrUnknownBuild
	}
	if len(matches) > 1 {
		return BuildProfile{}, fmt.Errorf("%w: %d profiles match", ErrAmbiguousBuild, len(matches))
	}
	return cloneProfile(matches[0]), nil
}

func BuiltinRegistry() Registry {
	registry, err := NewRegistry(BuildProfile{
		ID:                  R3T621153819RProfileID,
		Family:              Family,
		Manufacturer:        "Motorola",
		Model:               "F3",
		Build:               "R3T621_G_15.38.19R",
		ResourceLoadAddress: 0x0600e000,
		PieceHashes: map[Role]string{
			RoleCode:     "c93da43f9a86c12ff7305d79daca00b9388d556bed492d30bf398c5b2380c839",
			RoleResource: "5d92e5390f9c58abdfb3ab9e3ab7161e063c641877de215702d9f9b32607e349",
		},
		Reset: ResetVector{
			LoadAddress: CodeLoadAddress, ResetAddress: ResetAddress,
			FirstInstruction: 0xea000024, BranchTarget: ResetBranchTarget,
		},
	})
	if err != nil {
		panic(err)
	}
	return registry
}
