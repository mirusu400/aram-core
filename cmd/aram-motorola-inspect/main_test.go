package main

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/loader/motorola"
)

func TestCLIUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{nil, 2}, {[]string{"one", "two", "three"}, 2}, {[]string{"--help"}, 0},
		{[]string{"--startup"}, 2}, {[]string{"--startup", "1"}, 2},
	} {
		var out, diag bytes.Buffer
		if got := run(tc.args, &out, &diag); got != tc.code || !strings.Contains(out.String()+diag.String(), usage) {
			t.Fatalf("exit %d, expected %d with usage", got, tc.code)
		}
	}
}

func TestBoardFlagCombinations(t *testing.T) {
	for _, args := range [][]string{
		{"--startup", "1", "--screen", "screen.png", "piece"},
		{"--startup", "1", "--boot", "2", "piece"},
		{"--boot", "0", "piece"},
		{"--boot", "1000000001", "piece"},
		{"--screen=", "piece"},
		{"--language-pack", "lp.mot", "piece"},
		{"--boot", "1", "--flex=", "piece"},
		{"--boot", "1", "--language-pack", "lp", "--f3-boot-rom", "vectors", "piece"},
	} {
		var out, diag bytes.Buffer
		if code := run(args, &out, &diag); code != 2 || out.Len() != 0 {
			t.Fatalf("%v produced exit %d and stdout %q", args, code, &out)
		}
	}
}

func TestSaveScreen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "frame.png")
	if err := saveScreen(path, nil); err == nil {
		t.Fatal("exported an absent frame")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("empty capture created a file")
	}
	frame := image.NewRGBA(image.Rect(0, 0, 2, 1))
	frame.SetRGBA(1, 0, color.RGBA{G: 255, A: 255})
	if err := saveScreen(path, frame); err != nil {
		t.Fatal(err)
	}
	if err := saveScreen(path, image.NewRGBA(frame.Rect)); err == nil {
		t.Fatal("overwrote an existing file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := png.Decode(bytes.NewReader(data))
	if err != nil || got.Bounds() != frame.Bounds() || color.RGBAModel.Convert(got.At(1, 0)) != frame.RGBAAt(1, 0) {
		t.Fatalf("PNG capture changed the guest pixels: %v", err)
	}
}

func TestCLIInvalidStartupBudget(t *testing.T) {
	for _, budget := range []string{"", "0", "-1", "1000001", "18446744073709551616", "private-input"} {
		var out, diag bytes.Buffer
		if code := run([]string{"--startup", budget, "private-file"}, &out, &diag); code != 2 || out.Len() != 0 ||
			!strings.Contains(diag.String(), "1..1000000") || strings.Contains(diag.String(), "private") {
			t.Errorf("invalid budget produced exit %d, stdout %q, stderr %q", code, &out, &diag)
		}
	}
}

func TestStartupFetchAndZeroWrite(t *testing.T) {
	for _, tc := range []struct {
		permission    cpu.Permissions
		access, value string
	}{
		{cpu.PermissionExecute, "fetch", ""},
		{cpu.PermissionWrite, "write", "0x0"},
	} {
		trace := motorola.StartupTrace{
			CPU:   cpu.Result{Reason: cpu.StopFault, Err: cpu.ErrInvalidAddress},
			Fault: &motorola.StartupFault{Address: 0x1122, Width: 4, Permission: tc.permission},
		}
		s, err := describeStartup(trace, nil)
		if err != nil || s.Fault == nil || s.Fault.Access != tc.access || s.Fault.Value != tc.value {
			t.Fatalf("unexpected %s fault: %+v, %v", tc.access, s, err)
		}
	}
}

func TestStartupErrorsOmitInputDetails(t *testing.T) {
	private := errors.New("private-host-path")
	for _, setupErr := range []error{nil, private} {
		trace := motorola.StartupTrace{CPU: cpu.Result{Reason: cpu.StopFault, Err: private}}
		if _, err := describeStartup(trace, setupErr); err == nil || strings.Contains(err.Error(), private.Error()) {
			t.Fatal("expected a path-free startup diagnostic")
		}
	}
}

func TestCLIRejectsInputsWithoutIdentifyingThem(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Valid S0/S1/S9 records identify a format, but only an exact digest
	// permits a model or build in the JSON report.
	valid := write("sensitive-package", "S0030000FC\nS104000001FA\nS9030000FC\n")
	shx := write("sensitive-shx", "P2K Superfile private-content")
	other := write("sensitive-other", "private-content")
	missing := filepath.Join(dir, "sensitive-missing")
	for _, tc := range []struct {
		inputs []string
		want   string
	}{
		{[]string{valid}, errUnknown.Error()},
		{[]string{"--startup", "1", valid}, errUnknown.Error()},
		{[]string{shx}, "could not validate motorola-p2k-shx"},
		{[]string{other}, "unsupported firmware format"},
		{[]string{valid, other}, "F3 code and resource pair"},
		{[]string{valid, missing}, "piece 1"},
		{[]string{"--startup", "1", "--", "-sensitive-missing"}, "piece 0"},
		{[]string{dir}, "regular file"},
	} {
		var out, diag bytes.Buffer
		code := run(tc.inputs, &out, &diag)
		got := diag.String()
		if code != 1 || out.Len() != 0 || !strings.Contains(got, tc.want) {
			t.Errorf("exit %d, stdout %q, stderr %q, expected %q", code, out.String(), got, tc.want)
		}
		for _, forbidden := range []string{dir, "sensitive-", "private-content"} {
			if strings.Contains(got, forbidden) {
				t.Error("diagnostic exposed input data")
			}
		}
	}
}
