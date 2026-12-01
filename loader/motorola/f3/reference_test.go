//go:build firmware_reference

package f3

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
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
	if !layout.Resource.AddressKnown || layout.Resource.LoadAddress != 0x0600e000 || layout.Resource.Executable {
		t.Fatal("wrong resource destination for the reference SBF")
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
	result, err := ProbeStartup(context.Background(), set, pkg, 16)
	if err != nil {
		t.Fatal(err)
	}
	if result.CPU.Reason != cpu.StopFault || result.CPU.Instructions != 3 || !errors.Is(result.CPU.Err, cpu.ErrInvalidAddress) {
		t.Fatalf("F3 startup stop = %+v", result.CPU)
	}
	fault := result.Fault
	if fault == nil || fault.PC != 0x060800a0 || fault.Address != 0xffff9800 ||
		fault.Permission != cpu.PermissionWrite || fault.Width != 2 || fault.Value != 0x2002 || fault.Mode != cpu.ModeARM {
		t.Fatalf("first F3 device access = %+v", fault)
	}
	board, err := BootBoard(context.Background(), set, pkg, 2_000_000)
	if err != nil {
		t.Fatal(err)
	}
	if board.CPU.Reason != cpu.StopFault || board.CPU.Instructions != 1130593 || board.Elapsed != board.CPU.Instructions ||
		board.Fault == nil || board.Fault.PC != 0x061c8100 || board.Fault.Address != 0xfffffd00 ||
		board.Fault.Width != 2 || board.Fault.Permission != cpu.PermissionWrite ||
		board.Screen != nil || board.PixelWrites != 0 || board.EPDRefreshes != 0 || board.EPDBanks != [8]uint32{} {
		t.Fatalf("unexpected F3 board stop: %+v, fault %+v", board.CPU, board.Fault)
	}
	// Partial instruction budgets cannot expose a made-up intermediate R5.
	const before = 835724
	partial, err := BootBoard(context.Background(), set, pkg, before+4)
	if err != nil || partial.Fault == nil || partial.Fault.PC != 0x061ba530 || partial.CPU.Instructions != before {
		t.Fatalf("interrupted proof %+v, %v", partial.CPU, err)
	}
	joined, err := BootBoard(context.Background(), set, pkg, before+5)
	if err != nil || joined.CPU.Reason != cpu.StopBudget || joined.CPU.PC != 0x061c3d4a || joined.CPU.Instructions != before+5 || joined.Elapsed != before+5 {
		t.Fatalf("common boundary %+v, %v", joined.CPU, err)
	}
	// Compare with a concrete architectural input in the test harness.
	vectors := make([]byte, BootVectorSize)
	binary.LittleEndian.PutUint32(vectors, 0xea003ffd)
	for offset := 4; offset < len(vectors); offset += 4 {
		binary.LittleEndian.PutUint32(vectors[offset:], 0xe28ff302)
	}
	concrete, err := BootBoardWithBootROM(context.Background(), set, pkg, 2_000_000, vectors)
	if err != nil || concrete.Fault == nil || concrete.Fault.Address != board.Fault.Address || concrete.CPU.Instructions != board.CPU.Instructions || concrete.Fault.PC != board.Fault.PC {
		t.Fatalf("concrete guest execution diverged: %+v vs %+v (%v)", concrete.CPU, board.CPU, err)
	}
	if vectorPath := os.Getenv("ARAM_MOTOROLA_F3_BOOT_ROM"); vectorPath != "" {
		rom, err := os.ReadFile(vectorPath)
		if err != nil {
			t.Fatal("read local LoCosto vectors failed")
		}
		withROM, err := BootBoardWithBootROM(context.Background(), set, pkg, 2_000_000, rom)
		if err != nil {
			t.Fatal(err)
		}
		if withROM.CPU.Instructions != board.CPU.Instructions || withROM.Fault == nil || withROM.Fault.Address != board.Fault.Address {
			t.Fatalf("supplied boot vectors diverged after patch-list probe: %+v", withROM.CPU)
		}
		t.Logf("with caller-supplied LoCosto vectors: %+v", withROM.CPU)
	}
}
