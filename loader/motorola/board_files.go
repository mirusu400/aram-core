package motorola

import (
	"context"
	"errors"
	"image"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/firmwareset"
	"github.com/mirusu400/aram-core/loader/motorola/internal/calypso"
)

// NewBoardFromSet opens an unordered set containing a Compal handset image and
// any matching service packs. Source hashes identify the independent partitions.
func NewBoardFromSet(ctx context.Context, set firmwareset.Set) (*Board, error) {
	if ctx == nil {
		return nil, errors.New("missing Compal board context")
	}
	var base firmwareset.Set
	var packs BoardPacks
	for i := 0; i < set.Len(); i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		piece, err := set.Piece(i)
		if err != nil {
			return nil, err
		}
		slot := &base
		switch piece.SHA256() {
		case c155Language.sourceSHA:
			slot = &packs.Language
		case c155Flex.sourceSHA:
			slot = &packs.Flex
		}
		if slot.Len() != 0 {
			return nil, errors.New("multiple firmware files for the same Compal partition")
		}
		if set.Len() == 1 {
			*slot = set
		} else {
			*slot, err = firmwareset.NewSet([]firmwareset.Source{{ReaderAt: piece, Size: piece.Size()}})
			if err != nil {
				return nil, err
			}
		}
	}
	if base.Len() == 0 {
		return nil, errors.New("missing Compal main firmware image")
	}
	pkg, err := Inspect(base)
	if err != nil {
		return nil, err
	}
	return NewBoardWithPacks(ctx, base, pkg, packs)
}

// Display returns a copy of the live, guest-written LCD, including in-progress
// transfers. An unpowered panel has no image.
func (b *Board) Display() *image.RGBA { return b.panel.Snapshot() }

func (b *Board) Profile() BuildProfile { return b.profile }

func (b *Board) CPUIdentity() cpu.Identity {
	if b.session == nil {
		return cpu.Identity{}
	}
	return b.session.Identity()
}

func (b *Board) ExecutionMode() cpu.Mode {
	if b.session == nil {
		return cpu.ModeARM
	}
	return b.session.ExecutionMode()
}

// SaveMedia captures persistent NOR changes independently of volatile board state.
func (b *Board) SaveMedia() ([]byte, error) {
	if b.session == nil {
		return nil, errors.New("Compal board is closed")
	}
	return b.nor.SaveMedia()
}

// PowerCycle resets SRAM, peripherals, CPU and display. A nil overlay retains
// on-board NOR. Supplying a saved overlay starts a fresh boot with that medium.
func (b *Board) PowerCycle(ctx context.Context, media []byte) error {
	if ctx == nil || b.session == nil {
		return errors.New("missing Compal board session or context")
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
	next, err := newPoweredBoard(ctx, b.profile, b.entry, nor)
	if err != nil {
		return err
	}
	nor.Reset()
	if err := b.session.Close(); err != nil {
		next.Close()
		return err
	}
	*b = *next
	return nil
}

// Controls lists the external matrix contacts on this handset.
func (b *Board) Controls() []string { return calypso.KeyNames() }

// SetKey changes a physical matrix contact and updates the Calypso IRQ level.
func (b *Board) SetKey(name string, pressed bool) error {
	if b.session == nil {
		return errors.New("Compal board is closed")
	}
	return b.clock.SetKey(name, pressed)
}
