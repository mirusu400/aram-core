package c215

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

// EmulatedRevision selects the MSM silicon revision supported by this board.
// Its ID has been exercised by the stock searcher initialization.
const EmulatedRevision uint16 = 0xe0

// Board carries the CPU, NOR, RAM and display across instruction slices.
type Board struct {
	session *romprobe.Session
	lcd     *compallcd.ParallelRGB444
	msm     *registerBank
	nor     *calypso.NOR
	profile Profile
}

// NewBoard accepts the raw hardware revision at 0x0300075c. Its exact value
// on the original C215 production board has not been measured.
func NewBoard(ctx context.Context, set firmwareset.Set, revision uint16) (*Board, error) {
	pkg, err := Inspect(set)
	if err != nil {
		return nil, err
	}
	profile, err := BuiltinRegistry().Match(pkg)
	if err != nil {
		return nil, err
	}
	img, err := Normalize(set, pkg)
	if err != nil {
		return nil, err
	}
	factory := bytes.Repeat([]byte{0xff}, 8<<20)
	if _, err = img.ReadAt(factory[:img.Size], 0); err != nil {
		return nil, err
	}
	nor, err := calypso.NewW30B(factory)
	if err != nil {
		return nil, err
	}
	return newPoweredBoard(ctx, profile, nor, revision)
}

func newPoweredBoard(ctx context.Context, profile Profile, nor *calypso.NOR, revision uint16) (*Board, error) {
	lcd := compallcd.NewParallelRGB444()
	bus := system.NewBus()
	if err := bus.MapXIP("Intel W30", 0, nor.Size(), nor); err != nil {
		return nil, err
	}
	if err := bus.MapRAM("PSRAM", 0x01000000, 4<<20); err != nil {
		return nil, err
	}
	// QDSP download descriptors in the original image contain CPU addresses
	// and word counts for program and shared data. The ARM can populate them
	// while the QDSP is in reset.
	for _, bank := range []struct {
		name       string
		base, size uint32
	}{
		{"QDSP program", 0x03020000, 0x800},
		{"QDSP data A", 0x03060000, 0x8000},
		{"QDSP data B", 0x03070000, 0x8000},
	} {
		if err := bus.MapRAM(bank.name, bank.base, bank.size); err != nil {
			return nil, err
		}
	}
	dspReset := registerBank{}
	dspReset.allowWrites([]uint16{0}, system.Width16)
	if err := bus.MapMMIO("QDSP reset", 0x03078000, 2, &dspReset); err != nil {
		return nil, err
	}
	if err := bus.MapMMIO("parallel LCD", 0x02000000, 4, lcd); err != nil {
		return nil, err
	}
	msm := registerBank{revision: revision, msm: true}
	msm.allowWrites(msmByteWrites[:], system.Width8)
	msm.allowWrites(msmHalfwordWrites[:], system.Width16)
	msm.allowWrites(msmWordWrites[:], system.Width32)
	if err := bus.MapMMIO("MSM registers", 0x03000000, 0x1000, &msm); err != nil {
		return nil, err
	}
	ebi := registerBank{}
	ebi.allowWrites(ebiByteWrites[:], system.Width8)
	ebi.allowWrites(ebiHalfwordWrites[:], system.Width16)
	ebi.allowWrites(ebiWordWrites[:], system.Width32)
	if err := bus.MapMMIO("external bus interface", 0x04800000, 0x100, &ebi); err != nil {
		return nil, err
	}
	session, err := romprobe.NewSession(ctx, bus, 0, &msm)
	if err != nil {
		return nil, err
	}
	return &Board{session: session, lcd: lcd, msm: &msm, nor: nor, profile: profile}, nil
}

func (b *Board) Run(ctx context.Context, budget uint64) (romprobe.Result, error) {
	return b.session.Run(ctx, budget)
}

func (b *Board) Screen() *image.RGBA        { return b.lcd.Snapshot() }
func (b *Board) PixelWrites() uint64        { return b.lcd.PixelWrites() }
func (b *Board) Close() error               { return b.session.Close() }
func (b *Board) Profile() Profile           { return b.profile }
func (b *Board) CPUIdentity() cpu.Identity  { return b.session.Identity() }
func (b *Board) ExecutionMode() cpu.Mode    { return b.session.ExecutionMode() }
func (b *Board) SaveMedia() ([]byte, error) { return b.nor.SaveMedia() }

func (b *Board) PowerCycle(ctx context.Context, media []byte) error {
	if ctx == nil {
		return errors.New("missing C215 board context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	nor := b.nor
	if media != nil {
		var err error
		nor, err = nor.WithMedia(media)
		if err != nil {
			return err
		}
	}
	next, err := newPoweredBoard(ctx, b.profile, nor, b.msm.revision)
	if err != nil {
		return err
	}
	if err := b.Close(); err != nil {
		next.Close()
		return err
	}
	nor.Reset()
	*b = *next
	return nil
}

type registerBank struct {
	msm         bool
	revision    uint16
	writeWidths [0x1000 / 4]system.Width
	latches     [0x1000 / 4]uint32
	cpu         system.InterruptLineSink
	pending     [2]uint16
	timerPhase  uint64
	keys        [5]byte
	endPressed  bool
}

func (b *registerBank) allowWrites(offsets []uint16, width system.Width) {
	for _, off := range offsets {
		b.writeWidths[off/4] |= width
	}
}

func (b *registerBank) Reset() error {
	clear(b.latches[:])
	b.pending = [2]uint16{}
	b.timerPhase = 0
	return b.updateIRQ()
}

func (b *registerBank) ConnectCPU(sink system.InterruptLineSink) { b.cpu = sink }

// Guest software selects the periodic timer with bit 1 and advances its clock
// by 5 ms per interrupt. The virtual CPU timeline uses 64 ns per instruction.
func (b *registerBank) Advance(retired uint64) error {
	const timerPeriod = 5_000_000 / 64
	if b.latches[0x6e0/4]&2 == 0 {
		return nil
	}
	b.timerPhase += retired
	if b.timerPhase < timerPeriod {
		return nil
	}
	b.timerPhase %= timerPeriod
	b.pending[0] |= 0x200
	return b.updateIRQ()
}

func (b *registerBank) updateIRQ() error {
	if b.cpu == nil {
		return nil
	}
	asserted := b.pending[0]&uint16(b.latches[0xfc4/4]) | b.pending[1]&uint16(b.latches[0xfc8/4])
	return b.cpu.SetInterruptLine(cpu.InterruptIRQ, asserted != 0)
}

func (b *registerBank) Write(offset uint32, width system.Width, value uint32) error {
	if offset >= 0x1000 || offset%4 != 0 || (width != 1 && width != 2 && width != 4) || b.writeWidths[offset/4]&width == 0 {
		return fmt.Errorf("unsupported register write at %#x, width %d", offset, width)
	}
	if b.msm && (offset == 0xfb0 || offset == 0xfb4) {
		b.pending[(offset-0xfb0)/4] &^= uint16(value)
		return b.updateIRQ()
	}
	mask := uint32(0xffffffff)
	if width == system.Width8 {
		mask = 0xff
	} else if width == system.Width16 {
		mask = 0xffff
	}
	b.latches[offset/4] = b.latches[offset/4]&^mask | value&mask
	if b.msm && (offset == 0xfc4 || offset == 0xfc8) {
		return b.updateIRQ()
	}
	if b.msm && offset == 0x6e0 && value&2 == 0 {
		b.timerPhase = 0
	}
	return nil
}

func (b *registerBank) Read(offset uint32, width system.Width) (uint32, error) {
	if b.msm {
		switch {
		case offset == 0x75c && width == system.Width16:
			return uint32(b.revision), nil
		case (offset == 0xfb0 || offset == 0xfb4) && width == system.Width16:
			return uint32(b.pending[(offset-0xfb0)/4]), nil
		case offset == 0x670 && width == system.Width16:
			return uint32(b.keyInputs()), nil
		case (offset == 0x1a0 || offset == 0xe40) && width == system.Width16, offset == 0x700 && width == system.Width32, offset == 0xe38 && width == system.Width8:
			// No external line asserted at reset on the emulated board.
			return 0, nil
		case (offset == 0x004 || offset == 0x6e0) && width == system.Width8:
			return b.latches[offset/4] & 0xff, nil
		case (offset == 0x660 || offset == 0x664 || offset == 0x674 || offset == 0xa90 || offset == 0xa9c || offset == 0xe44) && width == system.Width16:
			return b.latches[offset/4] & 0xffff, nil
		}
	}
	return 0, fmt.Errorf("unsupported register read at %#x, width %d", offset, width)
}
