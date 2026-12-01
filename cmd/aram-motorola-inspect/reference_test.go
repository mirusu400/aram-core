//go:build firmware_reference

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The optional reference files stay outside the repository. Exercise the same
// argument handling and JSON output as an installed command.
func TestPrivateReports(t *testing.T) {
	for _, tc := range []struct {
		model, build, entry, target string
		records, sections           int
	}{
		{"C139", "E86.1.0.01", "0x00000000", "", 85916, 0},
		{"C155", "0.4.84", "0x00000000", "", 207619, 0},
		{"C215", "03.21", "", "0x00001c74", 0, 0},
		{"C350", "R312ULS_G_09.04.74R", "", "", 94071, 4},
		{"V60s", "8610_02.0F.05", "", "0x00000124", 0, 0},
	} {
		t.Run(tc.model, func(t *testing.T) {
			env := "ARAM_MOTOROLA_" + strings.ToUpper(tc.model) + "_REFERENCE"
			path := os.Getenv(env)
			if path == "" {
				t.Skip("reference file is not configured")
			}
			r := privateReport(t, path)
			if r.Model != tc.model || r.Build != tc.build || r.ProfileID == "" || r.Entry != tc.entry || r.Target != tc.target || r.Records != tc.records || r.Sections != tc.sections || len(r.Pieces) != 1 {
				t.Fatalf("unexpected report for %s: %+v", tc.model, r)
			}
		})
	}
}

func TestPrivateF3Pair(t *testing.T) {
	dir := os.Getenv("ARAM_MOTOROLA_F3_REFERENCE_DIR")
	if dir == "" {
		t.Skip("F3 reference directory is not configured")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal("could not read reference directory")
	}
	var paths []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && filepath.Ext(entry.Name()) == ".bin" {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	if len(paths) != 2 {
		t.Fatal("expected two F3 pieces")
	}
	for order := 0; order < 2; order++ {
		r := privateReport(t, paths...)
		if r.Model != "F3" || r.Build != "R3T621_G_15.38.19R" || r.Reset != "0x06080000" || r.Target != "0x06080098" || r.CodePiece == nil || *r.CodePiece < 0 || *r.CodePiece >= len(r.Pieces) || len(r.Pieces) != 2 || r.Pieces[*r.CodePiece].Size != 0x180000 {
			t.Fatalf("unexpected F3 report: %+v", r)
		}
		paths[0], paths[1] = paths[1], paths[0]
	}
}

func privateReport(t *testing.T, paths ...string) report {
	t.Helper()
	var out, diag bytes.Buffer
	if run(paths, &out, &diag) != 0 {
		t.Fatalf("inspection failed: %s", &diag)
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}
