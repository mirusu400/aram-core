//go:build firmware_reference

package main

import (
	"bytes"
	"encoding/json"
	"image/png"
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
			if r.Model != tc.model || r.Build != tc.build || r.ProfileID == "" || r.Entry != tc.entry || r.Target != tc.target || r.Records != tc.records || r.Sections != tc.sections || len(r.Pieces) != 1 || r.Startup != nil {
				t.Fatalf("unexpected report for %s: %+v", tc.model, r)
			}
			if r.Board != nil {
				t.Fatal("inspection unexpectedly ran the board")
			}
			switch tc.model {
			case "C139":
				checkStartup(t, []string{path}, "0x0000089c", 2, startupFault{"0x000008a0", "0xfffffd02", 2, "read", ""})
			case "C155":
				checkStartup(t, []string{path}, "0x0000004c", 2, startupFault{"0x00000050", "0xfffffd02", 2, "read", ""})
			default:
				var out, diag bytes.Buffer
				if code := run([]string{"--startup", "1", path}, &out, &diag); code != 1 || out.Len() != 0 ||
					strings.TrimSpace(diag.String()) != "startup probe is unavailable for "+tc.model {
					t.Fatalf("unexpected startup result for %s: exit %d, stderr %q", tc.model, code, &diag)
				}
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
		if r.Model != "F3" || r.Build != "R3T621_G_15.38.19R" || r.Reset != "0x06080000" || r.Target != "0x06080098" || r.CodePiece == nil || *r.CodePiece < 0 || *r.CodePiece >= len(r.Pieces) || len(r.Pieces) != 2 || r.Pieces[*r.CodePiece].Size != 0x180000 || r.Startup != nil {
			t.Fatalf("unexpected F3 report: %+v", r)
		}
		checkStartup(t, paths, "0x06080098", 3, startupFault{"0x060800a0", "0xffff9800", 2, "write", "0x2002"})
		paths[0], paths[1] = paths[1], paths[0]
	}
	b := privateReport(t, append([]string{"--boot", "2000000"}, paths...)...).Board
	if b == nil || b.DSP == nil || b.DSP.Blocks != 16 || b.DSP.Words != 7911 ||
		b.DSP.WordPC != "0xa302" || !b.DSP.NeedsProgramROM || b.EPDRefreshes == nil {
		t.Fatalf("unexpected DSP or display status: %+v", b)
	}
}

func checkStartup(t *testing.T, paths []string, nextPC string, retired uint64, want startupFault) {
	t.Helper()
	s := privateReport(t, append([]string{"--startup", "1"}, paths...)...).Startup
	if s == nil || s.Budget != 1 || s.Stop != "budget" || s.Retired != 1 || s.PC != nextPC || s.Fault != nil {
		t.Fatalf("one instruction from reset: %+v", s)
	}
	s = privateReport(t, append([]string{"--startup", "1024"}, paths...)...).Startup
	if s == nil || s.Budget != 1024 || s.Stop != "memory_fault" || s.Retired != retired || s.Fault == nil || *s.Fault != want {
		t.Fatalf("expected %+v after %d instructions, got %+v", want, retired, s)
	}
}

func TestPrivateC139BootScreen(t *testing.T) {
	path := os.Getenv("ARAM_MOTOROLA_C139_REFERENCE")
	if path == "" {
		t.Skip("C139 reference is not configured")
	}
	dest := filepath.Join(t.TempDir(), "idle.png")
	r := privateReport(t, "--screen", dest, path)
	if r.Board == nil || r.Board.Stop != "budget" || r.Board.Elapsed != screenBudget ||
		r.Board.Retired == 0 || r.Board.Retired > r.Board.Elapsed ||
		r.Board.Resets != 1 || r.Board.Width != 96 || r.Board.Height != 64 || r.Startup != nil {
		t.Fatalf("unexpected board state: %+v", r.Board)
	}
	f, err := os.Open(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil || img.Bounds().Dx() != 96 || img.Bounds().Dy() != 64 {
		t.Fatalf("invalid C139 capture: %v", err)
	}
}

func TestPrivateC155BootInputs(t *testing.T) {
	base := os.Getenv("ARAM_MOTOROLA_C155_REFERENCE")
	lp := os.Getenv("ARAM_MOTOROLA_C155_LANGUAGE_PACK")
	flex := os.Getenv("ARAM_MOTOROLA_C155_FLEX")
	if base == "" || lp == "" || flex == "" {
		t.Skip("C155 service files are not configured")
	}
	dest := filepath.Join(t.TempDir(), "insert-sim.png")
	r := privateReport(t, "--screen", dest, "--language-pack", lp, "--flex", flex, base)
	if r.Board == nil || r.Board.Stop != "budget" || r.Board.Elapsed != c155ServiceScreenBudget ||
		r.Board.Resets != 1 || r.Board.Width != 98 || r.Board.Height != 67 ||
		r.BootInputs["language_pack"] != "68232401b76b9365e0fd760a3354324f86e5880f7b7530c4ae4d2bce5958f0bf" ||
		r.BootInputs["flex"] != "3ff8b7778160f607c350dd340396c1c90e559d6f75d67b4484ac67b5c973d0f8" {
		t.Fatalf("unexpected C155 companion manifest or board state: %+v", r)
	}
	var out, diag bytes.Buffer
	if code := run([]string{"--boot", "1", "--language-pack", flex, base}, &out, &diag); code != 1 || out.Len() != 0 || strings.Contains(diag.String(), flex) {
		t.Fatalf("unexpected response for a misplaced service file: %d %q", code, &diag)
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
