package v60s

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
)

const syntheticImageSize = 4 << 10

func syntheticFlatImage() []byte {
	image := bytes.Repeat([]byte{0xff}, syntheticImageSize)
	words := [...]uint32{
		0xea000047, // B 0x124
		0xe59ff044,
		0xe59ff044,
		0xe59ff044,
		0xe59ff044,
		0xe1a00000,
		0xe59ff040,
		0xe59ff040,
	}
	for index, word := range words {
		binary.LittleEndian.PutUint32(image[index*4:], word)
	}
	// The first original instruction after reset is intentionally ordinary.
	binary.LittleEndian.PutUint32(image[0x124:], 0xe1a00000)
	return image
}

func syntheticSet(t *testing.T, images ...[]byte) firmwareset.Set {
	t.Helper()
	sources := make([]firmwareset.Source, len(images))
	for index, image := range images {
		sources[index] = firmwareset.Source{ReaderAt: bytes.NewReader(image), Size: int64(len(image))}
	}
	set, err := firmwareset.NewSet(sources)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func syntheticProfile(t *testing.T, pkg Package) BuildProfile {
	t.Helper()
	profile := BuildProfile{
		ID: "test.synthetic", Family: FamilyFlatJTAG,
		Manufacturer: "Test", Model: "Synthetic", Build: "fixture",
		PieceSHA256: pkg.Piece.SHA256, Size: pkg.Piece.Size,
		MappingAddress: 0, ResetAddress: 0, ResetTarget: pkg.Vectors.ResetTarget,
	}
	if err := profile.validate(); err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestInspectAndNormalizeSyntheticFlatJTAG(t *testing.T) {
	set := syntheticSet(t, syntheticFlatImage())
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	if pkg.Family != FamilyFlatJTAG || pkg.Piece.Index != 0 || pkg.Piece.Size != syntheticImageSize {
		t.Fatalf("package = %+v", pkg)
	}
	if pkg.Vectors.ResetTarget != 0x124 {
		t.Fatalf("reset target = %#x, want 0x124", pkg.Vectors.ResetTarget)
	}
	profile := syntheticProfile(t, pkg)
	registry, err := NewRegistry(profile)
	if err != nil {
		t.Fatal(err)
	}
	matched, err := registry.Match(pkg)
	if err != nil || matched.ID != profile.ID {
		t.Fatalf("match = %+v, %v", matched, err)
	}
	image, err := Normalize(set, pkg, matched)
	if err != nil {
		t.Fatal(err)
	}
	if image.Identity() != profile.ID || image.Size() != syntheticImageSize ||
		image.MappingAddress() != 0 || image.ResetAddress() != 0 || image.ResetTarget() != 0x124 {
		t.Fatalf("normalized image = id %q size %#x mapping %#x reset %#x -> %#x",
			image.Identity(), image.Size(), image.MappingAddress(), image.ResetAddress(), image.ResetTarget())
	}
	var got [4]byte
	if _, err := image.ReadAt(got[:], 0x124); err != nil {
		t.Fatal(err)
	}
	if word := binary.LittleEndian.Uint32(got[:]); word != 0xe1a00000 {
		t.Fatalf("word at reset target = %#x", word)
	}
	if count, err := image.ReadAt(make([]byte, 8), image.Size()-4); count != 4 || !errors.Is(err, io.EOF) {
		t.Fatalf("tail read = %d, %v", count, err)
	}
	if _, err := image.ReadAt(got[:], -1); !errors.Is(err, ErrInvalidLayout) {
		t.Fatalf("negative read error = %v", err)
	}
	if _, err := image.ReadAt(nil, image.Size()+1); !errors.Is(err, io.EOF) {
		t.Fatalf("out-of-range empty read error = %v", err)
	}
}

func TestInspectRejectsAmbiguousAndMalformedImages(t *testing.T) {
	valid := syntheticFlatImage()
	t.Run("multiple pieces", func(t *testing.T) {
		_, err := Inspect(syntheticSet(t, valid, valid))
		if !errors.Is(err, ErrAmbiguousImage) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("short", func(t *testing.T) {
		_, err := Inspect(syntheticSet(t, valid[:128]))
		if !errors.Is(err, ErrNotFlatJTAG) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("conditional reset branch", func(t *testing.T) {
		bad := append([]byte(nil), valid...)
		binary.LittleEndian.PutUint32(bad, 0x1a000047)
		_, err := Inspect(syntheticSet(t, bad))
		if !errors.Is(err, ErrNotFlatJTAG) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("reset branch outside image", func(t *testing.T) {
		bad := append([]byte(nil), valid...)
		binary.LittleEndian.PutUint32(bad, 0xea001000)
		_, err := Inspect(syntheticSet(t, bad))
		if !errors.Is(err, ErrNotFlatJTAG) {
			t.Fatalf("error = %v", err)
		}
	})
	t.Run("malformed exception vector", func(t *testing.T) {
		bad := append([]byte(nil), valid...)
		binary.LittleEndian.PutUint32(bad[4:], 0)
		_, err := Inspect(syntheticSet(t, bad))
		if !errors.Is(err, ErrNotFlatJTAG) {
			t.Fatalf("error = %v", err)
		}
	})
}

func TestNormalizeRejectsAlteredMetadataAndUnknownProfile(t *testing.T) {
	set := syntheticSet(t, syntheticFlatImage())
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	profile := syntheticProfile(t, pkg)

	altered := pkg
	altered.Vectors.ResetTarget += 4
	if _, err := Normalize(set, altered, profile); !errors.Is(err, ErrInvalidLayout) {
		t.Fatalf("altered package error = %v", err)
	}
	profile.PieceSHA256 = string(bytes.Repeat([]byte{'0'}, sha256.Size*2))
	if _, err := Normalize(set, pkg, profile); !errors.Is(err, ErrUnknownBuild) {
		t.Fatalf("unknown profile error = %v", err)
	}
}

func TestRegistryRejectsAmbiguousExactProfiles(t *testing.T) {
	set := syntheticSet(t, syntheticFlatImage())
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	first := syntheticProfile(t, pkg)
	second := first
	second.ID = "test.synthetic-copy"
	registry, err := NewRegistry(first, second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Match(pkg); !errors.Is(err, ErrAmbiguousBuild) {
		t.Fatalf("error = %v", err)
	}
}

func TestExecuteResetInstructionUsesOriginalBytes(t *testing.T) {
	set := syntheticSet(t, syntheticFlatImage())
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	image, err := Normalize(set, pkg, syntheticProfile(t, pkg))
	if err != nil {
		t.Fatal(err)
	}
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	result, err := image.ExecuteResetInstruction(context.Background(), backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reason != cpu.StopBudget || result.Instructions != 1 || result.PC != 0x124 {
		t.Fatalf("result = %+v", result)
	}
	var memory [4]byte
	if err := backend.ReadMemory(0, memory[:]); err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(memory[:]) != pkg.Vectors.ResetInstruction {
		t.Fatal("loader modified the reset instruction")
	}
}
