package f3

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
)

func TestInspectNormalizeAndStepSyntheticSet(t *testing.T) {
	set := syntheticSet(t, true)
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	if !pkg.Complete() {
		t.Fatal("package is incomplete")
	}
	if pkg.Pieces[RoleCode].Index != 1 || pkg.Pieces[RoleResource].Index != 0 {
		t.Fatalf("roles depend on source order: %#v", pkg.Pieces)
	}
	if pkg.Reset.LoadAddress != CodeLoadAddress || pkg.Reset.ResetAddress != ResetAddress ||
		pkg.Reset.FirstInstruction != 0xea000024 || pkg.Reset.BranchTarget != ResetBranchTarget {
		t.Fatalf("unexpected reset evidence: %#v", pkg.Reset)
	}
	if _, err := BuiltinRegistry().Match(pkg); !errors.Is(err, ErrUnknownBuild) {
		t.Fatalf("synthetic set matched a private identity: %v", err)
	}

	registry := syntheticRegistry(t, pkg)
	layout, err := NormalizeWithRegistry(set, pkg, registry)
	if err != nil {
		t.Fatal(err)
	}
	if !layout.Code.AddressKnown || layout.Code.LoadAddress != CodeLoadAddress || !layout.Code.Executable {
		t.Fatalf("unexpected code layout: %#v", layout.Code)
	}
	if layout.Resource.AddressKnown || layout.Resource.Executable || layout.Resource.LoadAddress != 0 {
		t.Fatalf("resource address was invented: %#v", layout.Resource)
	}

	image, err := ReconstructResetImageWithRegistry(set, pkg, registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(image.Bytes) != int(CodeSize) || image.SHA256 != pkg.Pieces[RoleCode].SHA256 {
		t.Fatalf("unexpected reset image: size=%d hash=%s", len(image.Bytes), image.SHA256)
	}
	boundary, err := StepFirstOriginalInstruction(image)
	if err != nil {
		t.Fatal(err)
	}
	if boundary.BeforePC != ResetAddress || boundary.Instruction != 0xea000024 || boundary.AfterPC != ResetBranchTarget {
		t.Fatalf("unexpected first instruction boundary: %#v", boundary)
	}
}

func TestProbeStartupHonorsExactProfileBudgetAndReadOnlyCode(t *testing.T) {
	code, resource := syntheticBytes()
	target := ResetBranchTarget - CodeLoadAddress
	binary.LittleEndian.PutUint32(code[target:], 0xe3a0105a)   // mov r1, #0x5a
	binary.LittleEndian.PutUint32(code[target+4:], 0xe5cf1000) // strb r1, [pc]
	set, err := firmwareset.NewSet([]firmwareset.Source{
		{ReaderAt: bytes.NewReader(resource), Size: int64(len(resource))},
		{ReaderAt: bytes.NewReader(code), Size: int64(len(code))},
	})
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ProbeStartup(context.Background(), set, pkg, 16); !errors.Is(err, ErrUnknownBuild) {
		t.Fatalf("builtin registry accepted synthetic image: %v", err)
	}
	for _, budget := range []uint64{0, MaxStartupInstructions + 1} {
		if _, err := ProbeStartup(context.Background(), set, pkg, budget); err == nil || errors.Is(err, ErrUnknownBuild) {
			t.Fatalf("budget %d should fail before profile matching: %v", budget, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ProbeStartup(ctx, set, pkg, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation should precede profile matching: %v", err)
	}
	registry := syntheticRegistry(t, pkg)
	before, err := probeStartupWithRegistry(context.Background(), set, pkg, registry, 2)
	if err != nil {
		t.Fatal(err)
	}
	if before.CPU.Reason != cpu.StopBudget || before.CPU.Err != nil || before.CPU.Instructions != 2 ||
		before.CPU.PC != ResetBranchTarget+4 || before.Fault != nil {
		t.Fatalf("budget stop = %+v", before)
	}
	result, err := probeStartupWithRegistry(context.Background(), set, pkg, registry, 16)
	if err != nil {
		t.Fatal(err)
	}
	if result.CPU.Reason != cpu.StopFault || result.CPU.Instructions != 2 || !errors.Is(result.CPU.Err, cpu.ErrPermissionDenied) {
		t.Fatalf("ROM write stop = %+v", result.CPU)
	}
	fault := result.Fault
	if fault == nil || fault.PC != ResetBranchTarget+4 || fault.Address != ResetBranchTarget+12 ||
		fault.Permission != cpu.PermissionWrite || fault.Width != 1 || fault.Value != 0x5a || fault.Mode != cpu.ModeARM {
		t.Fatalf("ROM write = %+v", fault)
	}
}

func TestInspectRejectsWrongCountAndDuplicateRole(t *testing.T) {
	code, _ := syntheticBytes()
	one, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: bytes.NewReader(code), Size: int64(len(code))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(one); !errors.Is(err, ErrIncompleteSet) {
		t.Fatalf("one-piece error = %v, want ErrIncompleteSet", err)
	}

	twoCode, err := firmwareset.NewSet([]firmwareset.Source{
		{ReaderAt: bytes.NewReader(code), Size: int64(len(code))},
		{ReaderAt: bytes.NewReader(code), Size: int64(len(code))},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(twoCode); !errors.Is(err, ErrDuplicateRole) {
		t.Fatalf("duplicate error = %v, want ErrDuplicateRole", err)
	}
}

func TestInspectReportsOffsetForMalformedVector(t *testing.T) {
	code, resource := syntheticBytes()
	binary.LittleEndian.PutUint32(code[0x10:0x14], 0)
	set, err := firmwareset.NewSet([]firmwareset.Source{
		{ReaderAt: bytes.NewReader(code), Size: int64(len(code))},
		{ReaderAt: bytes.NewReader(resource), Size: int64(len(resource))},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Inspect(set)
	var formatErr *FormatError
	if !errors.As(err, &formatErr) || !errors.Is(err, ErrNotF3) {
		t.Fatalf("error = %v, want FormatError wrapping ErrNotF3", err)
	}
	if formatErr.Role != RoleCode || formatErr.Offset != 0x10 {
		t.Fatalf("unexpected error location: %#v", formatErr)
	}
}

func TestNormalizeRejectsForgedMetadata(t *testing.T) {
	set := syntheticSet(t, false)
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	registry := syntheticRegistry(t, pkg)
	forged := pkg
	forged.Pieces = make(map[Role]Piece, len(pkg.Pieces))
	for role, piece := range pkg.Pieces {
		forged.Pieces[role] = piece
	}
	piece := forged.Pieces[RoleResource]
	piece.SHA256 = pkg.Pieces[RoleCode].SHA256
	forged.Pieces[RoleResource] = piece
	if _, err := NormalizeWithRegistry(set, forged, registry); err == nil {
		t.Fatal("forged package metadata was accepted")
	}
}

func TestStepFirstOriginalInstructionRejectsMutation(t *testing.T) {
	image := ResetImage{
		LoadAddress: ResetAddress, EntryAddress: ResetAddress,
		FirstInstruction: 0xea000024, BranchTarget: ResetBranchTarget,
		Bytes: []byte{0, 0, 0, 0},
	}
	if _, err := StepFirstOriginalInstruction(image); !errors.Is(err, ErrUnsupportedFirstInstruction) {
		t.Fatalf("error = %v, want ErrUnsupportedFirstInstruction", err)
	}
}

func TestRegistryRejectsInvalidProfiles(t *testing.T) {
	profile := BuildProfile{
		ID: "test", Family: Family, Manufacturer: "Motorola", Model: "F3", Build: "synthetic",
		PieceHashes: map[Role]string{RoleCode: "bad", RoleResource: "bad"},
		Reset:       ResetVector{LoadAddress: CodeLoadAddress, ResetAddress: ResetAddress, FirstInstruction: 0xea000024, BranchTarget: ResetBranchTarget},
	}
	if _, err := NewRegistry(profile); err == nil {
		t.Fatal("invalid hashes were accepted")
	}
}

func syntheticSet(t *testing.T, reverse bool) firmwareset.Set {
	t.Helper()
	code, resource := syntheticBytes()
	sources := []firmwareset.Source{
		{ReaderAt: bytes.NewReader(code), Size: int64(len(code))},
		{ReaderAt: bytes.NewReader(resource), Size: int64(len(resource))},
	}
	if reverse {
		sources[0], sources[1] = sources[1], sources[0]
	}
	set, err := firmwareset.NewSet(sources)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func syntheticBytes() ([]byte, []byte) {
	code := make([]byte, int(CodeSize))
	binary.LittleEndian.PutUint32(code[0:4], 0xea000024)
	for offset := 8; offset <= 0x20; offset += 4 {
		binary.LittleEndian.PutUint32(code[offset:offset+4], 0xe59ff014)
	}
	targets := [...]uint32{
		CodeLoadAddress + 0x40,
		CodeLoadAddress + 0x44,
		CodeLoadAddress + 0x48,
		CodeLoadAddress + 0x4c,
		CodeLoadAddress + 0x50,
		CodeLoadAddress + 0x304,
		CodeLoadAddress + 0x32c,
	}
	for index, target := range targets {
		offset := 0x24 + index*4
		binary.LittleEndian.PutUint32(code[offset:offset+4], target)
	}
	resource := make([]byte, int(ResourceSize))
	copy(resource[0:4], []byte{0x01, 0x0d, 0x01, 0x0c})
	copy(resource[10:14], []byte{0x03, 0x0d, 0x03, 0x0c})
	return code, resource
}

func syntheticRegistry(t *testing.T, pkg Package) Registry {
	t.Helper()
	registry, err := NewRegistry(BuildProfile{
		ID: "motorola.f3.synthetic", Family: Family,
		Manufacturer: "Motorola", Model: "F3", Build: "synthetic",
		PieceHashes: map[Role]string{
			RoleCode: pkg.Pieces[RoleCode].SHA256, RoleResource: pkg.Pieces[RoleResource].SHA256,
		},
		Reset: pkg.Reset,
	})
	if err != nil {
		t.Fatal(err)
	}
	return registry
}
