package c215

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/firmwareset"
)

func TestInspectNormalizeAndExecuteSyntheticResetBranch(t *testing.T) {
	data := syntheticFlatImage(0x80, 0x40)
	set := newTestSet(t, bytes.NewReader(data), int64(len(data)))
	pkg, err := Inspect(set)
	checkTestError(t, err)
	if pkg.Family != FamilyFlatARMQCOM || pkg.EntryOffset != 0x40 || pkg.ResetVectorOffset != 0 {
		t.Fatalf("package = %+v", pkg)
	}

	registry, err := NewRegistry(Profile{
		ID:                "motorola.synthetic.test",
		Manufacturer:      "Motorola",
		Model:             "Synthetic",
		Build:             "test",
		Size:              pkg.Size,
		SHA256:            pkg.SHA256,
		LoadAddress:       0x1000,
		ResetVectorOffset: 0,
	})
	checkTestError(t, err)
	image, err := NormalizeWithRegistry(set, pkg, registry)
	checkTestError(t, err)
	if image.BaseAddress != 0x1000 || image.ResetVectorAddress != 0x1000 || image.EntryAddress != 0x1040 || image.EntryMode != cpu.ModeARM {
		t.Fatalf("normalized addresses = base %#x reset %#x entry %#x", image.BaseAddress, image.ResetVectorAddress, image.EntryAddress)
	}

	var original [4]byte
	_, err = image.ReadAt(original[:], image.ResetVectorAddress)
	checkTestError(t, err)
	backend := interpreter.New()
	t.Cleanup(func() { _ = backend.Close() })
	checkTestError(t, backend.Map(
		image.BaseAddress,
		image.Size,
		cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute,
	))
	checkTestError(t, backend.WriteMemory(image.ResetVectorAddress, original[:]))
	result := backend.Run(context.Background(), image.ResetVectorAddress, cpu.ModeARM, 1)
	if result.Err != nil || result.Reason != cpu.StopBudget || result.Instructions != 1 || result.PC != image.EntryAddress {
		t.Fatalf("first original instruction result = %+v", result)
	}
}

func TestDecodeARMBranchSignExtendsBackwardTarget(t *testing.T) {
	target, err := decodeARMBranch(0xeafffffc, 0x100)
	checkTestError(t, err)
	if target != 0xf8 {
		t.Fatalf("backward branch target = %#x, want 0xf8", target)
	}
}

func TestInspectReadsOnlyBoundedHeaderAfterSetHashing(t *testing.T) {
	reader := &trackingReaderAt{data: syntheticFlatImage(0x2000, 0x40)}
	set := newTestSet(t, reader, int64(len(reader.data)))
	reader.reads = nil

	_, err := Inspect(set)
	checkTestError(t, err)
	if len(reader.reads) != 1 || reader.reads[0].offset != 0 || reader.reads[0].size != headerSize {
		t.Fatalf("inspection reads = %+v, want one %d-byte header read", reader.reads, headerSize)
	}
}

func TestInspectRejectsUnsupportedShapeAndResetInstruction(t *testing.T) {
	tests := []struct {
		name   string
		mutate func([]byte)
	}{
		{name: "missing-qcom", mutate: func(data []byte) { copy(data[qcomMarkerOffset:], "NOPE") }},
		{name: "branch-with-link", mutate: func(data []byte) { binary.LittleEndian.PutUint32(data, 0xeb00000e) }},
		{name: "conditional-branch", mutate: func(data []byte) { binary.LittleEndian.PutUint32(data, 0x1a00000e) }},
		{name: "target-past-image", mutate: func(data []byte) { binary.LittleEndian.PutUint32(data, 0xea000100) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data := syntheticFlatImage(0x80, 0x40)
			test.mutate(data)
			set := newTestSet(t, bytes.NewReader(data), int64(len(data)))
			if _, err := Inspect(set); !errors.Is(err, ErrNotFlatImage) {
				t.Fatalf("Inspect error = %v, want ErrNotFlatImage", err)
			}
		})
	}

	data := syntheticFlatImage(0x80, 0x40)
	set, err := firmwareset.NewSet([]firmwareset.Source{
		{ReaderAt: bytes.NewReader(data), Size: int64(len(data))},
		{ReaderAt: bytes.NewReader(data), Size: int64(len(data))},
	})
	checkTestError(t, err)
	if _, err := Inspect(set); !errors.Is(err, ErrNotFlatImage) {
		t.Fatalf("multi-piece Inspect error = %v, want ErrNotFlatImage", err)
	}
}

func TestRegistryRequiresExactWholeImageIdentity(t *testing.T) {
	original := syntheticFlatImage(0x80, 0x40)
	originalSet := newTestSet(t, bytes.NewReader(original), int64(len(original)))
	originalPackage, err := Inspect(originalSet)
	checkTestError(t, err)
	registry, err := NewRegistry(Profile{
		ID:                "motorola.synthetic.exact",
		Manufacturer:      "Motorola",
		Model:             "Synthetic",
		Build:             "exact",
		Size:              originalPackage.Size,
		SHA256:            originalPackage.SHA256,
		ResetVectorOffset: 0,
	})
	checkTestError(t, err)

	mutated := append([]byte(nil), original...)
	mutated[len(mutated)-1] ^= 0xff
	mutatedSet := newTestSet(t, bytes.NewReader(mutated), int64(len(mutated)))
	mutatedPackage, err := Inspect(mutatedSet)
	checkTestError(t, err)
	if _, err := registry.Match(mutatedPackage); !errors.Is(err, ErrUnknownBuild) {
		t.Fatalf("mutated Match error = %v, want ErrUnknownBuild", err)
	}
	if _, err := NormalizeWithRegistry(mutatedSet, originalPackage, registry); !errors.Is(err, ErrPackageChanged) {
		t.Fatalf("stale Normalize error = %v, want ErrPackageChanged", err)
	}
}

func TestImageReadAtIsBounded(t *testing.T) {
	data := syntheticFlatImage(0x80, 0x40)
	set := newTestSet(t, bytes.NewReader(data), int64(len(data)))
	pkg, err := Inspect(set)
	checkTestError(t, err)
	registry, err := NewRegistry(Profile{
		ID: "motorola.synthetic.bounds", Manufacturer: "Motorola", Model: "Synthetic", Build: "bounds",
		Size: pkg.Size, SHA256: pkg.SHA256, LoadAddress: 0x2000,
	})
	checkTestError(t, err)
	image, err := NormalizeWithRegistry(set, pkg, registry)
	checkTestError(t, err)
	if _, err := image.ReadAt(make([]byte, 1), 0x1fff); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("read below image error = %v", err)
	}
	if _, err := image.ReadAt(make([]byte, 2), 0x207f); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("read past image error = %v", err)
	}
}

func syntheticFlatImage(size int, target uint32) []byte {
	data := make([]byte, size)
	imm24 := (target - 8) >> 2
	binary.LittleEndian.PutUint32(data, 0xea000000|imm24)
	copy(data[qcomMarkerOffset:], "QCOM")
	return data
}

func newTestSet(t *testing.T, reader io.ReaderAt, size int64) firmwareset.Set {
	t.Helper()
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: reader, Size: size}})
	checkTestError(t, err)
	return set
}

func checkTestError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type trackingReaderAt struct {
	data  []byte
	reads []struct {
		offset int64
		size   int
	}
}

func (r *trackingReaderAt) ReadAt(destination []byte, offset int64) (int, error) {
	r.reads = append(r.reads, struct {
		offset int64
		size   int
	}{offset: offset, size: len(destination)})
	if offset < 0 || offset >= int64(len(r.data)) {
		return 0, io.EOF
	}
	count := copy(destination, r.data[offset:])
	if count != len(destination) {
		return count, io.EOF
	}
	return count, nil
}
