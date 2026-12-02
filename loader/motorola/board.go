package motorola

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/calypso"
	"github.com/mirusu400/aram-core/loader/motorola/internal/compallcd"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

const MaxBoardInstructions = romprobe.MaxBoardInstructions

// BoardResult reports the final CPU state and guest-written display contents.
type BoardResult struct {
	StartupTrace
	Screen      *image.RGBA
	PixelWrites uint64
	// Resets counts guest watchdog resets since the board was created.
	Resets uint64
}

// Board is one powered-on handset. Successive Run calls retain its guest state.
type Board struct {
	profile      BuildProfile
	nor          *calypso.NOR
	bus          *system.Bus
	clock        *calypso.BootClock
	resetDevices []system.Device
	panel        *compallcd.Device
	session      *romprobe.Session
	entry        uint32
	resets       uint64
	simCard      *calypso.OfflineSIM
	simInserted  bool
}

// BootBoard runs a bounded slice from a fresh, unformatted board.
func BootBoard(ctx context.Context, set firmwareset.Set, pkg Package, budget uint64) (BoardResult, error) {
	if budget == 0 || budget > MaxBoardInstructions {
		return BoardResult{}, fmt.Errorf("invalid Compal board budget")
	}
	b, err := NewBoard(ctx, set, pkg)
	if err != nil {
		return BoardResult{}, err
	}
	defer b.Close()
	return b.Run(ctx, budget)
}

func NewBoard(ctx context.Context, set firmwareset.Set, pkg Package) (*Board, error) {
	return NewBoardWithPacks(ctx, set, pkg, BoardPacks{})
}

// NewBoardWithPacks initializes the handset flash from its main software and
// exact service packs before executing the reset vector.
func NewBoardWithPacks(ctx context.Context, set firmwareset.Set, pkg Package, packs BoardPacks) (*Board, error) {
	if ctx == nil {
		return nil, fmt.Errorf("missing Compal board context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	profile, err := BuiltinRegistry().Match(pkg)
	if err != nil {
		return nil, err
	}
	im, err := Normalize(set, pkg)
	if err != nil {
		return nil, err
	}
	flashSize := 0x400000
	if profile.ID == C155R0484ProfileID {
		flashSize = 0x800000
	}
	flash := bytes.Repeat([]byte{0xff}, flashSize)
	for _, seg := range im.Segments {
		if uint64(seg.Address)+uint64(len(seg.Bytes)) > uint64(len(flash)) {
			return nil, fmt.Errorf("image exceeds onboard flash")
		}
		copy(flash[seg.Address:], seg.Bytes)
	}
	if err = packs.load(ctx, profile, im, flash); err != nil {
		return nil, err
	}
	newFlash := calypso.NewNOR
	if profile.ID == C155R0484ProfileID {
		newFlash = calypso.NewC155NOR
	}
	nor, err := newFlash(flash)
	if err != nil {
		return nil, err
	}
	return newPoweredBoard(ctx, profile, im.EntryAddress, nor, nil, false)
}

func newPoweredBoard(ctx context.Context, profile BuildProfile, entry uint32, nor *calypso.NOR, card *calypso.OfflineSIM, inserted bool) (*Board, error) {
	ramSize := uint32(0x80000)
	if profile.ID == C155R0484ProfileID {
		ramSize = 0x200000
	}
	bus := system.NewBus()
	if err := bus.MapXIP("flash", 0, nor.Size(), nor); err != nil {
		return nil, err
	}
	if err := bus.MapXIP("flash-cs0-alias", 0x03000000, nor.Size(), nor); err != nil {
		return nil, err
	}
	if err := bus.MapRAM("internal-sram", 0x00800000, 0x40000); err != nil {
		return nil, err
	}
	if err := bus.MapRAM("external-sram", 0x01000000, ramSize); err != nil {
		return nil, err
	}
	if err := bus.MapRAM("dsp-api", 0xffd00000, 0x4000); err != nil {
		return nil, err
	}
	iota := calypso.NewIotaSPI()
	clock := calypso.NewBootClock(iota)
	if err := calypso.MapBootControls(bus, clock); err != nil {
		return nil, err
	}
	if inserted {
		clock.ConnectSIM(card)
	}
	if profile.ID == C155R0484ProfileID {
		if err := calypso.MapC155Melody(bus, clock); err != nil {
			return nil, err
		}
	}
	irda, modem := calypso.NewUART(), calypso.NewModemUART()
	if err := bus.MapMMIO("irda-uart", 0xffff5000, 0x14, irda); err != nil {
		return nil, err
	}
	if err := bus.MapMMIO("modem-uart", 0xffff5800, 0x14, modem); err != nil {
		return nil, err
	}
	if err := bus.MapMMIO("iota-spi", 0xfffe3000, 0x10, iota); err != nil {
		return nil, err
	}
	panel, err := compallcd.New(profile.Model)
	if err != nil {
		return nil, err
	}
	if err := bus.MapMMIO("uwire", compallcd.Base, compallcd.Size, panel); err != nil {
		return nil, err
	}
	s, err := romprobe.NewSession(ctx, bus, entry, clock)
	if err != nil {
		return nil, err
	}
	return &Board{profile: profile, nor: nor, simCard: card, simInserted: inserted, bus: bus, clock: clock, panel: panel, session: s, entry: entry, resetDevices: []system.Device{irda, modem, nor}}, nil
}

// Reset asserts an MCU watchdog reset. Flash, SRAM, and the powered external
// devices retain their data, including filesystem changes and the physical key.
func (b *Board) Reset(ctx context.Context) error {
	if ctx == nil || b.session == nil {
		return fmt.Errorf("missing Compal board session or context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, d := range b.resetDevices {
		if err := d.Reset(); err != nil {
			return err
		}
	}
	b.clock.WatchdogReset()
	s, err := romprobe.NewSession(ctx, b.bus, b.entry, b.clock)
	if err != nil {
		return err
	}
	b.session.Close()
	b.session = s
	b.resets++
	return nil
}

func (b *Board) Close() error {
	if b.session == nil {
		return nil
	}
	err := b.session.Close()
	b.session = nil
	return err
}

// Run returns the retired count for this slice. A guest-triggered reset continues
// at the reset vector for the remaining budget.
func (b *Board) Run(ctx context.Context, budget uint64) (BoardResult, error) {
	if b.session == nil || budget == 0 || budget > MaxBoardInstructions {
		return BoardResult{}, fmt.Errorf("invalid Compal board session or budget")
	}
	var trace StartupTrace
	var retired, elapsed uint64
	for elapsed < budget {
		r, err := b.session.Run(ctx, budget-elapsed)
		if err != nil {
			return BoardResult{}, err
		}
		trace = r
		retired += trace.CPU.Instructions
		elapsed += trace.Elapsed
		if !errors.Is(trace.CPU.Err, calypso.ErrWatchdogReset) {
			break
		}
		// A reset-triggering STR is reported before retirement by the diagnostic bus.
		if trace.Fault != nil {
			retired++
			elapsed++
		}
		if err = b.Reset(ctx); err != nil {
			return BoardResult{}, err
		}
		trace = StartupTrace{CPU: cpu.Result{PC: b.entry, Reason: cpu.StopBudget}}
	}
	trace.CPU.Instructions = retired
	trace.Elapsed = elapsed
	result := BoardResult{StartupTrace: trace, PixelWrites: b.panel.PixelWrites(), Resets: b.resets}
	if b.panel.HasContent() {
		result.Screen = b.panel.Snapshot()
	}
	return result, nil
}
