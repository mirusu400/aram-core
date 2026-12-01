package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{nil, 2}, {[]string{"one", "two", "three"}, 2}, {[]string{"--help"}, 0},
	} {
		var out, diag bytes.Buffer
		if got := run(tc.args, &out, &diag); got != tc.code || !strings.Contains(out.String()+diag.String(), usage) {
			t.Fatalf("exit %d, expected %d with usage", got, tc.code)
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
		{[]string{shx}, "could not validate motorola-p2k-shx"},
		{[]string{other}, "unsupported firmware format"},
		{[]string{valid, other}, "F3 code and resource pair"},
		{[]string{valid, missing}, "piece 1"},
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
