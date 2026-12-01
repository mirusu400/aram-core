//go:build firmware_reference

package motorola

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
)

func openReferenceBoard(t *testing.T, model string) *Board {
	t.Helper()
	path := os.Getenv("ARAM_MOTOROLA_" + model + "_REFERENCE")
	if path == "" {
		t.Skip("reference not configured")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: f, Size: stat.Size()}})
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	board, err := NewBoard(context.Background(), set, pkg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { board.Close() })
	return board
}

// Compare only complete images independently read on the original guest's
// LCD output. This S-record starts without a provisioned flash filesystem.
func TestC139OriginalBootScreens(t *testing.T) {
	b := openReferenceBoard(t, "C139")
	for _, stage := range []struct {
		name                         string
		instructions, resets, writes uint64
		rgba                         string
	}{
		{"FFS Formatting", 60_000_000, 0, 12_288, "1cddb87b85473738f154de0d5dab30454332f15ab03b1444a3ebfb82c05e026d"},
		{"Motorola boot animation", 90_000_000, 1, 49_152, "b87c62141452b84145cceff365f20a72bb369456bd32e7cd9faf29c1aa8d9409"},
		{"SIM card absent", 60_000_000, 1, 104_448, "60e02c217df58a8cc76a7cd09918dea62a2ad27e866f264a88e5c0fb01066934"},
	} {
		r, err := b.Run(context.Background(), stage.instructions)
		if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.CPU.Instructions != stage.instructions || r.Resets != stage.resets || r.PixelWrites != stage.writes || r.Screen == nil {
			t.Fatalf("%s: state=%+v reset=%d writes=%d, %v", stage.name, r.CPU, r.Resets, r.PixelWrites, err)
		}
		if r.Screen.Rect.Dx() != 96 || r.Screen.Rect.Dy() != 64 || fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix)) != stage.rgba {
			t.Fatalf("%s: unexpected LCD pixels %x", stage.name, sha256.Sum256(r.Screen.Pix))
		}
	}
}
