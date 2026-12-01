package motorola

import (
	"context"
	"fmt"

	"github.com/mirusu400/aram-core/firmwareset"
)

// BoardPacks holds independently distributed C155 service S-records. A zero
// set leaves the corresponding flash partition erased.
type BoardPacks struct {
	Language firmwareset.Set
	Flex     firmwareset.Set
}

type packPartition struct {
	name, sourceSHA, imageSHA string
	start, end                uint32
}

var c155Language = packPartition{"LP12_C155_0484", "68232401b76b9365e0fd760a3354324f86e5880f7b7530c4ae4d2bce5958f0bf", "a339b78d1b99b8395c63326a4e42fe89c230f7c7639e35dd49918101bbf4c484", 0x5e0000, 0x6c0000}
var c155Flex = packPartition{"FLEX_90_61_M304", "3ff8b7778160f607c350dd340396c1c90e559d6f75d67b4484ac67b5c973d0f8", "f1067e908948a9cc7638b6c664af26b3a3cc2d829f9be5a805a70cd782a00420", 0x6c0000, 0x700000}

func (slots BoardPacks) load(ctx context.Context, profile BuildProfile, main Image, flash []byte) error {
	for _, item := range []struct {
		part packPartition
		set  firmwareset.Set
	}{{c155Language, slots.Language}, {c155Flex, slots.Flex}} {
		if item.set.Len() == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if profile.ID != C155R0484ProfileID {
			return fmt.Errorf("Compal packs require the C155 0.4.84 main image")
		}
		piece, err := item.set.Piece(0)
		if err != nil {
			return err
		}
		if item.set.Len() != 1 || piece.SHA256() != item.part.sourceSHA {
			return fmt.Errorf("unexpected S-record for %s", item.part.name)
		}
		pkg, err := Inspect(item.set)
		if err != nil {
			return err
		}
		image, err := Normalize(item.set, pkg)
		if err != nil {
			return err
		}
		if image.SHA256 != item.part.imageSHA {
			return fmt.Errorf("%s data differs from the reference", item.part.name)
		}
		if err = item.part.install(flash, main, image); err != nil {
			return err
		}
	}
	return nil
}

func (p packPartition) install(flash []byte, main, pack Image) error {
	// Each slot has exclusive bounds. Check the complete range before copying.
	for _, seg := range pack.Segments {
		if seg.Address < p.start || seg.End() > uint64(p.end) || seg.End() > uint64(len(flash)) {
			return fmt.Errorf("%s segment exceeds its flash partition", p.name)
		}
		for _, other := range main.Segments {
			if uint64(seg.Address) < other.End() && uint64(other.Address) < seg.End() {
				return fmt.Errorf("%s overlaps the main S-record", p.name)
			}
		}
	}
	for _, seg := range pack.Segments {
		copy(flash[seg.Address:], seg.Bytes)
	}
	return nil
}
