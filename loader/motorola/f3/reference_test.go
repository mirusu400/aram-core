//go:build firmware_reference

package f3

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/mirusu400/aram-core/firmwareset"
)

func TestPrivateExactReference(t *testing.T) {
	directory := os.Getenv("ARAM_MOTOROLA_F3_REFERENCE_DIR")
	if directory == "" {
		t.Skip("ARAM_MOTOROLA_F3_REFERENCE_DIR is not set")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal("read reference directory failed")
	}

	var files []*os.File
	var sources []firmwareset.Source
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".bin" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatal("inspect reference piece failed")
		}
		if info.Size() != CodeSize && info.Size() != ResourceSize {
			continue
		}
		file, err := os.Open(filepath.Join(directory, entry.Name()))
		if err != nil {
			t.Fatal("open reference piece failed")
		}
		files = append(files, file)
		sources = append(sources, firmwareset.Source{ReaderAt: file, Size: info.Size()})
	}
	if len(sources) != 2 {
		t.Fatalf("found %d bounded candidate pieces, want 2", len(sources))
	}

	set, err := firmwareset.NewSet(sources)
	if err != nil {
		t.Fatal("hash reference set failed")
	}
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := BuiltinRegistry().Match(pkg)
	if err != nil {
		t.Fatal(err)
	}
	if profile.ID != R3T621153819RProfileID {
		t.Fatalf("profile ID = %q", profile.ID)
	}
	layout, err := Normalize(set, pkg)
	if err != nil {
		t.Fatal(err)
	}
	if layout.Resource.AddressKnown {
		t.Fatal("resource address was invented")
	}
	image, err := ReconstructResetImage(set, pkg)
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := StepFirstOriginalInstruction(image)
	if err != nil {
		t.Fatal(err)
	}
	if boundary.BeforePC != ResetAddress || boundary.AfterPC != ResetBranchTarget {
		t.Fatalf("unexpected boundary: %#v", boundary)
	}
}
