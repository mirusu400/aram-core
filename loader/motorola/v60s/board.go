package v60s

import (
	"context"
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/calypso"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

// Board runs the archived 8610 firmware from its own reset vector.
type Board struct {
	session *romprobe.Session
	flash   *calypso.NOR
	panel   *lcd
	msm     *chipset
	profile BuildProfile
}

func NewBoard(ctx context.Context, set firmwareset.Set) (*Board, error) {
	pkg, err := Inspect(set)
	if err != nil {
		return nil, err
	}
	profile, err := BuiltinRegistry().Match(pkg)
	if err != nil {
		return nil, err
	}
	img, err := Normalize(set, pkg, profile)
	if err != nil {
		return nil, err
	}
	raw := make([]byte, img.Size())
	if _, err := img.ReadAt(raw, 0); err != nil {
		return nil, err
	}
	flash, err := calypso.NewV60sNOR(raw)
	if err != nil {
		return nil, err
	}
	return powerOn(ctx, profile, flash)
}

func powerOn(ctx context.Context, profile BuildProfile, flash *calypso.NOR) (*Board, error) {
	bus := system.NewBus()
	if err := bus.MapXIP("8610 NOR", 0, flash.Size(), flash); err != nil {
		return nil, err
	}
	for _, bank := range []struct {
		name        string
		start, size uint32
	}{
		{"PSRAM", 0x01000000, 0x200000}, {"internal RAM", 0x03800000, 0x10000},
		{"QDSP program", 0x03020000, 0x10000}, {"QDSP data A", 0x03060000, 0x8000}, {"QDSP data B", 0x03070000, 0x8000},
	} {
		if err := bus.MapRAM(bank.name, bank.start, bank.size); err != nil {
			return nil, err
		}
	}
	msm := &chipset{registerBank: newRegisterBank(msmRegisters)}
	ext := &handsetIO{newRegisterBank(handsetRegisters)}
	panel := &lcd{controls: ext}
	reset := newRegisterBank([]registerAccess{{write: true, width: system.Width16, offsets: []uint16{0}}})
	for _, periph := range []struct {
		name        string
		start, size uint32
		dev         system.Device
	}{
		{"MSM", 0x03000000, 0x1000, msm}, {"external bus", 0x04800000, 0x1000, newRegisterBank(ebiRegisters)},
		{"handset I/O", 0x02800000, 0x40, ext}, {"internal LCD", 0x02000000, 1, panel},
		{"QDSP reset", 0x03078000, 2, reset},
	} {
		if err := bus.MapMMIO(periph.name, periph.start, periph.size, periph.dev); err != nil {
			return nil, err
		}
	}
	session, err := romprobe.NewSession(ctx, bus, profile.ResetAddress, msm)
	if err != nil {
		return nil, err
	}
	return &Board{session: session, flash: flash, panel: panel, msm: msm, profile: profile}, nil
}

func (b *Board) Run(ctx context.Context, n uint64) (romprobe.Result, error) {
	return b.session.Run(ctx, n)
}
func (b *Board) Profile() BuildProfile      { return b.profile }
func (b *Board) ExecutionMode() cpu.Mode    { return b.session.ExecutionMode() }
func (b *Board) CPUIdentity() cpu.Identity  { return b.session.Identity() }
func (b *Board) Screen() *image.RGBA        { return b.panel.snapshot() }
func (b *Board) PixelWrites() uint64        { return b.panel.pixelWrites }
func (b *Board) Close() error               { return b.session.Close() }
func (b *Board) SaveMedia() ([]byte, error) { return b.flash.SaveMedia() }
func (b *Board) PowerCycle(ctx context.Context, media []byte) error {
	if ctx == nil {
		return fmt.Errorf("missing V60s board context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	flash := b.flash
	if media != nil {
		var err error
		flash, err = flash.WithMedia(media)
		if err != nil {
			return err
		}
	}
	next, err := powerOn(ctx, b.profile, flash)
	if err != nil {
		return err
	}
	if err = b.Close(); err != nil {
		next.Close()
		return err
	}
	flash.Reset()
	*b = *next
	return nil
}
