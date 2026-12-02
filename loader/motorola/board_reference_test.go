//go:build firmware_reference

package motorola

import (
	"bytes"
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
		{"SIM card absent", 60_000_000, 1, 104_448, "5f00126a60acc60690359bf9fa7781eebcae27f34ab9b24a48c0e5e09efc9544"},
		{"SIM prompt after regulator sleep", 790_000_000, 1, 104_592, "5f00126a60acc60690359bf9fa7781eebcae27f34ab9b24a48c0e5e09efc9544"},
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
	const insertSIM = "e5a00e4e0deb98155b32303f7a1fe21f750ff8455488d05b1536b85b130280b1"
	for _, stage := range []struct {
		name                   string
		cycles, resets, writes uint64
		hash                   string
	}{
		{"formatting FMGR", 60_000_000, 0, 13_132, "56f36d81ba51cde85f3cd7a2a0fc35e897b4b35d9bcea32c74207096355f5575"},
		{"power-on animation", 186_000_000, 1, 26_264, "bef7514f8a9b7c26eab4cf1797cfc484a6e98b480a9a8d00f788c5d1901a8eab"},
		{"insert SIM", 94_000_000, 1, 85_502, insertSIM},
		{"insert SIM still displayed", 120_000_000, 1, 85_502, insertSIM},
		{"watchdog remains serviced", 340_000_000, 1, 85_952, insertSIM},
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

func TestOriginalKeypadDialEntry(t *testing.T) {
	for _, tc := range []struct {
		model         string
		boot          uint64
		digit, erased string
	}{
		{"C139", 220_000_000, "124c168df97ccf317ddc5d38280b347e9539df53a2c9189573da9bf5fb8d24ac", "80205d55c78097c0689508da0a9acfd753d43a7f7c91ff2c7b162209b4526ab5"},
		{"C155", 340_000_000, "8a97eadcf666bc21d8ab21c8e4c9fa5523ef7ede0e58dd857136de94a9d32ddc", "e5a00e4e0deb98155b32303f7a1fe21f750ff8455488d05b1536b85b130280b1"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			var packs BoardPacks
			if tc.model == "C155" {
				packs.Language = referenceSet(t, "ARAM_MOTOROLA_C155_LANGUAGE_REFERENCE")
				packs.Flex = referenceSet(t, "ARAM_MOTOROLA_C155_FLEX_REFERENCE")
			}
			board := openReferenceBoard(t, tc.model, packs)
			run := func(ticks uint64) BoardResult {
				t.Helper()
				r, err := board.Run(context.Background(), ticks)
				if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.Elapsed != ticks {
					t.Fatalf("run: %+v, %v", r.CPU, err)
				}
				return r
			}
			run(tc.boot)
			for _, action := range []struct{ name, rgba string }{{"digit-1", tc.digit}, {"soft-right", tc.erased}} {
				if err := board.SetKey(action.name, true); err != nil {
					t.Fatal(err)
				}
				run(8_000_000)
				if err := board.SetKey(action.name, false); err != nil {
					t.Fatal(err)
				}
				r := run(12_000_000)
				if r.Screen == nil || fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix)) != action.rgba {
					t.Fatalf("unexpected LCD after %s", action.name)
				}
			}
		})
	}
}

func TestOriginalOfflineSIMHome(t *testing.T) {
	for _, tc := range []struct{ model, initial, home, menu string }{
		{"C139", "82a0e3f12edd10bd590dd710122f987d5c8752e94a2c4d8840f2bc3949424239", "2077f804757e17a6a5eec0eca42420aeb7a06cf15bc6bdc1b9f376232d8586cc", "aa2c64edda0a73abbf730d9a0a3586bf8e5d97dde206495eed31c57ed778d7b8"},
		{"C155", "207a7766ee5c1b360b3ffcc5532be8288b4f696088dda617875d19e2871b7983", "65532c72f0218469a2706a90dd1e668eb42d94cd59e59c1497f0055a32c86991", "04f0053fe7e12ca6d031f1774a6a98e29fe61f267080fa8de8df1a0461b312ca"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			var packs BoardPacks
			if tc.model == "C155" {
				packs.Language = referenceSet(t, "ARAM_MOTOROLA_C155_LANGUAGE_REFERENCE")
				packs.Flex = referenceSet(t, "ARAM_MOTOROLA_C155_FLEX_REFERENCE")
			}
			board := openReferenceBoard(t, tc.model, packs)
			ctx := context.Background()
			if board.OfflineSIM() {
				t.Fatal("fresh board slot is occupied")
			}
			if err := board.RestartWithOfflineSIM(ctx, true); err != nil {
				t.Fatal(err)
			}
			run := func(ticks uint64) BoardResult {
				t.Helper()
				r, err := board.Run(ctx, ticks)
				if err != nil || r.CPU.Err != nil || r.CPU.Reason != cpu.StopBudget || r.Elapsed != ticks {
					t.Fatalf("run: %+v, %v", r.CPU, err)
				}
				return r
			}
			check := func(r BoardResult, hash string) {
				t.Helper()
				if r.Screen == nil || fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix)) != hash {
					t.Fatalf("unexpected %s display after %d writes", tc.model, r.PixelWrites)
				}
			}
			click := func(key string, afterRelease uint64) BoardResult {
				t.Helper()
				if err := board.SetKey(key, true); err != nil {
					t.Fatal(err)
				}
				run(8_000_000)
				if err := board.SetKey(key, false); err != nil {
					t.Fatal(err)
				}
				return run(afterRelease)
			}
			check(run(600_000_000), tc.initial)
			// Dismiss the stock first-run clock setting on either handset.
			check(click("soft-right", 92_000_000), tc.home)
			// The Messages icon animates. Observe the fully drawn menu during
			// the animation instead of depending on the phase of a GSM frame.
			r := click("menu", 1_000_000)
			for range 100 {
				if r.Screen != nil && fmt.Sprintf("%x", sha256.Sum256(r.Screen.Pix)) == tc.menu {
					break
				}
				r = run(1_000_000)
			}
			check(r, tc.menu)
			media, err := board.SaveMedia()
			if err != nil {
				t.Fatal(err)
			}
			if err := board.RestartWithOfflineSIM(ctx, false); err != nil {
				t.Fatal(err)
			}
			after, err := board.SaveMedia()
			if err != nil || !bytes.Equal(media, after) || board.OfflineSIM() || board.Display() != nil {
				t.Fatal("restarting with an empty slot lost NOR or retained volatile state")
			}
		})
	}
}
