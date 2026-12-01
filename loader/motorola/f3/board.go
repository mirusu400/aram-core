package f3

import (
	"context"
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

const MaxBoardInstructions = romprobe.MaxBoardInstructions

// BoardResult carries the CPU stop. Screen stays nil until the EPD commits a
// frame sent by the guest.
type BoardResult struct {
	StartupTrace
	Screen      *image.RGBA
	PixelWrites uint64
}

// BootBoard starts the exact F3 flash pair at its reset vector with the
// LoCosto board attached. All state is local to this invocation.
func BootBoard(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64) (BoardResult, error) {
	if ctx == nil || budget == 0 || budget > MaxBoardInstructions {
		return BoardResult{}, fmt.Errorf("F3 board requires a context and a budget in 1..%d", MaxBoardInstructions)
	}
	if err := ctx.Err(); err != nil {
		return BoardResult{}, err
	}
	layout, err := Normalize(set, pkg)
	if err != nil {
		return BoardResult{}, err
	}
	bus := system.NewBus()
	for _, region := range []Region{layout.Code, layout.Resource} {
		if !region.AddressKnown {
			return BoardResult{}, fmt.Errorf("unknown F3 %s address", region.Role)
		}
		data, err := readRegion(set, region)
		if err != nil {
			return BoardResult{}, err
		}
		if err = bus.MapROM(string(region.Role), region.LoadAddress, data); err != nil {
			return BoardResult{}, err
		}
	}
	if err = bus.MapRAM("locosto-sram", 0x08000000, 320*1024); err != nil {
		return BoardResult{}, err
	}
	if err = bus.MapRAM("locosto-dsp-api", 0xffd00000, 16*1024*2); err != nil {
		return BoardResult{}, err
	}
	if err = mapLoCostoResetDevices(bus); err != nil {
		return BoardResult{}, err
	}
	trace, err := romprobe.RunBus(ctx, bus, layout.Reset.ResetAddress, budget)
	return BoardResult{StartupTrace: trace}, err
}
