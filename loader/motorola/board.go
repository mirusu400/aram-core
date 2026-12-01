package motorola

import (
	"bytes"
	"context"
	"fmt"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/calypso"
	"github.com/mirusu400/aram-core/loader/motorola/internal/compallcd"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
	"image"
)

const MaxBoardInstructions = romprobe.MaxBoardInstructions

// BoardResult reports the final CPU state and guest-written display contents.
type BoardResult struct {
	StartupTrace
	Screen      *image.RGBA
	PixelWrites uint64
}

// BootBoard starts a fresh Compal board at the exact build's reset vector.
func BootBoard(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64) (BoardResult, error) {
	if ctx == nil || budget == 0 || budget > MaxBoardInstructions {
		return BoardResult{}, fmt.Errorf("invalid Compal board context or budget")
	}
	if err := ctx.Err(); err != nil {
		return BoardResult{}, err
	}
	profile, err := BuiltinRegistry().Match(pkg)
	if err != nil {
		return BoardResult{}, err
	}
	im, err := Normalize(set, pkg)
	if err != nil {
		return BoardResult{}, err
	}
	flashSize, ramSize := 0x400000, uint32(0x80000)
	if profile.ID == C155R0484ProfileID {
		flashSize, ramSize = 0x800000, 0x200000
	}
	flash := bytes.Repeat([]byte{0xff}, flashSize)
	for _, seg := range im.Segments {
		if uint64(seg.Address)+uint64(len(seg.Bytes)) > uint64(len(flash)) {
			return BoardResult{}, fmt.Errorf("image exceeds onboard flash")
		}
		copy(flash[seg.Address:], seg.Bytes)
	}
	bus := system.NewBus()
	if profile.ID == C139E861001ProfileID {
		nor, norErr := calypso.NewNOR(flash)
		if norErr != nil {
			return BoardResult{}, norErr
		}
		if err = bus.MapXIP("flash", 0, uint32(flashSize), nor); err != nil {
			return BoardResult{}, err
		}
	} else if err = bus.MapROM("flash", 0, flash); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapRAM("internal-sram", 0x00800000, 0x40000); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapRAM("external-sram", 0x01000000, ramSize); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapRAM("dsp-api", 0xffd00000, 0x4000); err != nil {
		return BoardResult{}, err
	}
	iota := calypso.NewIotaSPI()
	clock := calypso.NewBootClock(iota)
	if err = calypso.MapBootControls(bus, clock); err != nil {
		return BoardResult{}, err
	}
	if profile.ID == C155R0484ProfileID {
		if err = calypso.MapC155Melody(bus, clock); err != nil {
			return BoardResult{}, err
		}
	}
	if err = bus.MapMMIO("irda-uart", 0xffff5000, 0x14, calypso.NewUART()); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapMMIO("modem-uart", 0xffff5800, 0x14, calypso.NewModemUART()); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapMMIO("iota-spi", 0xfffe3000, 0x10, iota); err != nil {
		return BoardResult{}, err
	}
	panel, err := compallcd.New(profile.Model)
	if err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapMMIO("uwire", compallcd.Base, compallcd.Size, panel); err != nil {
		return BoardResult{}, err
	}
	trace, err := romprobe.RunClockedBus(ctx, bus, im.EntryAddress, budget, clock)
	result := BoardResult{StartupTrace: trace, PixelWrites: panel.PixelWrites()}
	if panel.HasContent() {
		result.Screen = panel.Snapshot()
	}
	return result, err
}
