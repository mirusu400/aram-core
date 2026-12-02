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

func referenceSet(t *testing.T, name string) firmwareset.Set {
	t.Helper()
	path := os.Getenv(name)
	if path == "" {
		t.Skipf("%s not configured", name)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	stat, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	set, err := firmwareset.NewSet([]firmwareset.Source{{ReaderAt: f, Size: stat.Size()}})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func openReferenceBoard(t *testing.T, model string, packs BoardPacks) *Board {
	t.Helper()
	set := referenceSet(t, "ARAM_MOTOROLA_"+model+"_REFERENCE")
	pkg, err := Inspect(set)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewBoardWithPacks(context.Background(), set, pkg, packs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

// Compare only complete images independently read on the original guest's
// LCD output. This S-record starts without a provisioned flash filesystem.
func TestC139OriginalBootScreens(t *testing.T) {
	b := openReferenceBoard(t, "C139", BoardPacks{})
	for _, stage := range []struct {
		name                         string
		instructions, resets, writes uint64
		rgba                         string
	}{
		{"FFS Formatting", 60_000_000, 0, 12_288, "1cddb87b85473738f154de0d5dab30454332f15ab03b1444a3ebfb82c05e026d"},
		{"Motorola boot animation", 90_000_000, 1, 49_152, "b87c62141452b84145cceff365f20a72bb369456bd32e7cd9faf29c1aa8d9409"},
		{"SIM card absent", 60_000_000, 1, 104_448, "60e02c217df58a8cc76a7cd09918dea62a2ad27e866f264a88e5c0fb01066934"},
		{"SIM prompt after regulator sleep", 790_000_000, 1, 104_592, "60e02c217df58a8cc76a7cd09918dea62a2ad27e866f264a88e5c0fb01066934"},
	} {
		r, err := b.Run(context.Background(), stage.instructions)
		if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.Elapsed != stage.instructions || r.CPU.Instructions > r.Elapsed || r.CPU.Instructions == 0 || r.Resets != stage.resets || r.PixelWrites != stage.writes || r.Screen == nil {
			t.Fatalf("%s: state=%+v reset=%d writes=%d, %v", stage.name, r.CPU, r.Resets, r.PixelWrites, err)
		}
		if r.Screen.Rect.Dx() != 96 || r.Screen.Rect.Dy() != 64 || fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix)) != stage.rgba {
			t.Fatalf("%s: unexpected LCD pixels %x", stage.name, sha256.Sum256(r.Screen.Pix))
		}
	}
}

func TestC155OriginalServicePacks(t *testing.T) {
	lang := referenceSet(t, "ARAM_MOTOROLA_C155_LANGUAGE_REFERENCE")
	flex := referenceSet(t, "ARAM_MOTOROLA_C155_FLEX_REFERENCE")
	for _, tc := range []struct {
		name  string
		packs BoardPacks
		want  string
	}{
		{"missing language pack", BoardPacks{Flex: flex}, "ad12d233ee5b1899cdeb0756a1672dd1c1c26384f1bcb1e4f3b6ecbab0f35b42"},
		{"formatting file manager", BoardPacks{Language: lang, Flex: flex}, "56f36d81ba51cde85f3cd7a2a0fc35e897b4b35d9bcea32c74207096355f5575"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := openReferenceBoard(t, "C155", tc.packs)
			r, err := b.Run(context.Background(), 60_000_000)
			if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.Screen == nil || r.Screen.Rect.Dx() != 98 || r.Screen.Rect.Dy() != 67 || r.PixelWrites != 13132 {
				t.Fatalf("frame: %+v, %v", r, err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix)); got != tc.want {
				t.Fatalf("RGBA hash %s", got)
			}
		})
	}
}

func TestC155OriginalBootScreens(t *testing.T) {
	packs := BoardPacks{
		Language: referenceSet(t, "ARAM_MOTOROLA_C155_LANGUAGE_REFERENCE"),
		Flex:     referenceSet(t, "ARAM_MOTOROLA_C155_FLEX_REFERENCE"),
	}
	board := openReferenceBoard(t, "C155", packs)
	const insertSIM = "0575c71348379644d0e07a1ae6d2f71dcf7100651ab6a673ee7f6c6d63e0ecf2"
	for _, stage := range []struct {
		name                   string
		cycles, resets, writes uint64
		hash                   string
	}{
		{"formatting FMGR", 60_000_000, 0, 13_132, "56f36d81ba51cde85f3cd7a2a0fc35e897b4b35d9bcea32c74207096355f5575"},
		{"power-on animation", 186_000_000, 1, 26_264, "bef7514f8a9b7c26eab4cf1797cfc484a6e98b480a9a8d00f788c5d1901a8eab"},
		{"insert SIM", 94_000_000, 1, 85_358, insertSIM},
		{"insert SIM still displayed", 120_000_000, 1, 85_358, insertSIM},
		{"watchdog remains serviced", 340_000_000, 1, 85_808, insertSIM},
	} {
		r, err := board.Run(context.Background(), stage.cycles)
		if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.Elapsed != stage.cycles || r.Resets != stage.resets || r.PixelWrites != stage.writes || r.Screen == nil {
			t.Fatalf("%s: state=%+v, elapsed=%d, resets=%d, writes=%d, err=%v", stage.name, r.CPU, r.Elapsed, r.Resets, r.PixelWrites, err)
		}
		got := fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix))
		if r.Screen.Rect.Dx() != 98 || r.Screen.Rect.Dy() != 67 || got != stage.hash {
			t.Fatalf("%s: bounds %v, RGBA %s", stage.name, r.Screen.Rect, got)
		}
	}
}

func TestOriginalBoardSetPowerCycle(t *testing.T) {
	ctx := context.Background()
	sources := make([]firmwareset.Source, 0, 3)
	for _, key := range []string{"ARAM_MOTOROLA_C155_FLEX_REFERENCE", "ARAM_MOTOROLA_C155_REFERENCE", "ARAM_MOTOROLA_C155_LANGUAGE_REFERENCE"} {
		piece, err := referenceSet(t, key).Piece(0)
		if err != nil {
			t.Fatal(err)
		}
		sources = append(sources, firmwareset.Source{ReaderAt: piece, Size: piece.Size()})
	}
	set, err := firmwareset.NewSet(sources)
	if err != nil {
		t.Fatal(err)
	}
	board, err := NewBoardFromSet(ctx, set)
	if err != nil {
		t.Fatal(err)
	}
	defer board.Close()
	first, err := board.Run(ctx, 340_000_000)
	if err != nil || first.CPU.Err != nil || first.Screen == nil {
		t.Fatalf("first boot: %v, %v", err, first.CPU.Err)
	}
	want := sha256.Sum256(first.Screen.Pix)
	media, err := board.SaveMedia()
	if err != nil {
		t.Fatal(err)
	}
	// Restore into a separate machine, as happens after closing the app.
	reopened, err := NewBoardFromSet(ctx, set)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.PowerCycle(ctx, media); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if reopened.Display() != nil {
			t.Fatal("LCD retained stale pixels across power cycle")
		}
		r, err := reopened.Run(ctx, 340_000_000)
		if err != nil || r.CPU.Err != nil || r.Resets != 0 || r.Screen == nil || sha256.Sum256(r.Screen.Pix) != want {
			t.Fatalf("reboot %d: %v / %v, %d resets", i, err, r.CPU.Err, r.Resets)
		}
		if err := reopened.PowerCycle(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
}
