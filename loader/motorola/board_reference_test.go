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
