// Command aram-motorola-inspect identifies local firmware pieces by exact build.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola"
	"github.com/mirusu400/aram-core/loader/motorola/c215"
	"github.com/mirusu400/aram-core/loader/motorola/f3"
	"github.com/mirusu400/aram-core/loader/motorola/p2k"
	"github.com/mirusu400/aram-core/loader/motorola/v60s"
)

const usage = "usage: aram-motorola-inspect <firmware-piece> [second-f3-piece]"

var errUnknown = errors.New("no exact built-in Motorola profile matches this firmware")

type report struct {
	Model     string                      `json:"model"`
	Build     string                      `json:"build"`
	ProfileID string                      `json:"profile_id"`
	Family    string                      `json:"family"`
	Pieces    []firmwareset.PieceManifest `json:"pieces"`
	Records   int                         `json:"record_count,omitempty"`
	Sections  int                         `json:"section_count,omitempty"`
	DataBytes uint64                      `json:"record_data_bytes,omitempty"`
	Entry     string                      `json:"entry_address,omitempty"`
	Reset     string                      `json:"reset_address,omitempty"`
	Target    string                      `json:"reset_branch_target,omitempty"`
	CodePiece *int                        `json:"code_piece_index,omitempty"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) < 1 || len(args) > 2 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	result, err := inspectFiles(args)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(result); err != nil {
		fmt.Fprintln(stderr, "could not write inspection report")
		return 1
	}
	return 0
}

func inspectFiles(paths []string) (report, error) {
	var sources []firmwareset.Source
	for i, path := range paths {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return report{}, fmt.Errorf("piece %d must be a readable regular file", i)
		}
		file, err := os.Open(path)
		if err != nil {
			return report{}, fmt.Errorf("could not open piece %d", i)
		}
		defer file.Close()
		info, err = file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > firmwareset.DefaultLimits.MaxPieceBytes {
			return report{}, fmt.Errorf("invalid piece %d type or size", i)
		}
		sources = append(sources, firmwareset.Source{ReaderAt: file, Size: info.Size()})
	}
	family, err := detect(sources)
	if err != nil {
		return report{}, err
	}
	set, err := firmwareset.NewSet(sources)
	if err != nil {
		return report{}, errors.New("could not read complete firmware set")
	}
	result, err := inspect(family, set)
	if err != nil {
		return report{}, err
	}
	result.Pieces = set.Manifest().Pieces
	return result, nil
}

func detect(sources []firmwareset.Source) (string, error) {
	if len(sources) == 2 {
		a, b := sources[0].Size, sources[1].Size
		if (a == f3.CodeSize && b == f3.ResourceSize) || (b == f3.CodeSize && a == f3.ResourceSize) {
			return f3.Family, nil
		}
		return "", errors.New("two-piece input requires an F3 code and resource pair")
	}
	src := sources[0]
	var header [36]byte
	prefix := header[:min(int64(len(header)), src.Size)]
	if n, _ := src.ReaderAt.ReadAt(prefix, 0); n != len(prefix) {
		return "", errors.New("could not read firmware header")
	}
	switch {
	case bytes.HasPrefix(prefix, []byte("P2K Superfile")):
		return p2k.FamilyP2KSHX, nil
	case bytes.HasPrefix(prefix, []byte("S0")):
		return motorola.FamilySRecord, nil
	case len(prefix) == len(header) && string(prefix[32:]) == "QCOM":
		return c215.FamilyFlatARMQCOM, nil
	case src.Size == f3.CodeSize || src.Size == f3.ResourceSize:
		return "", errors.New("unrecognized single piece of F3 size; supply both pieces for F3")
	case len(prefix) >= 4 && prefix[3] == 0xea:
		return v60s.FamilyFlatJTAG, nil
	default:
		return "", errors.New("unsupported firmware format")
	}
}

func address(n uint32) string { return fmt.Sprintf("0x%08x", n) }

func inspect(family string, set firmwareset.Set) (report, error) {
	r := report{Family: family}
	// Loader errors can wrap host I/O errors or describe input bytes. Only
	// return format-level diagnostics at the command boundary.
	bad := fmt.Errorf("could not validate %s structure", family)
	switch family {
	case motorola.FamilySRecord:
		pkg, err := motorola.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := motorola.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Records, r.DataBytes, r.Entry = pkg.RecordCount, pkg.DataBytes, address(pkg.EntryAddress)
	case p2k.FamilyP2KSHX:
		pkg, err := p2k.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := p2k.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Records, r.DataBytes, r.Sections = pkg.RecordCount, pkg.DataBytes, len(pkg.Sections)
	case c215.FamilyFlatARMQCOM:
		pkg, err := c215.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := c215.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Reset = address(profile.LoadAddress + pkg.ResetVectorOffset)
		r.Target = address(profile.LoadAddress + pkg.EntryOffset)
	case v60s.FamilyFlatJTAG:
		pkg, err := v60s.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := v60s.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Reset, r.Target = address(profile.ResetAddress), address(profile.ResetTarget)
	case f3.Family:
		pkg, err := f3.Inspect(set)
		if err != nil {
			return report{}, bad
		}
		profile, err := f3.BuiltinRegistry().Match(pkg)
		if err != nil {
			return report{}, errUnknown
		}
		r.Model, r.Build, r.ProfileID = profile.Model, profile.Build, profile.ID
		r.Reset, r.Target = address(pkg.Reset.ResetAddress), address(pkg.Reset.BranchTarget)
		codeIndex := pkg.Pieces[f3.RoleCode].Index
		r.CodePiece = &codeIndex
	default:
		return report{}, errors.New("unsupported firmware format")
	}
	return r, nil
}
