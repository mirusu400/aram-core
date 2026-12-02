package systemmachine

import (
	"bytes"

	"github.com/mirusu400/aram-core/loader/samsung"
	"github.com/mirusu400/aram-core/system"
)

// samsungDownloadECC constructs the spare bytes omitted by a data-only WBIN.
// The downloader programmed every codeword containing ELF segment data, even
// when all 512 of its data bytes happened to be 0xff. Use the same final spare
// byte parity-presence marker as QualcommNAND.programChunk.
func samsungDownloadECC(config *system.QualcommNANDConfig, regions []samsung.FlashRegion, headers []samsung.ELF32ProgramHeader, identity string) error {
	const dataSize = 512
	const spareSize = 16
	const codewordsPerChunk = 256

	config.SpareSize = config.PageSize / dataSize * spareSize
	spare, err := system.NewErasedCOWFlash(config.Capacity/dataSize*spareSize, config.EraseBlockSize/dataSize*spareSize, identity)
	if err != nil {
		return err
	}
	codewords := bytes.Repeat([]byte{0xff}, codewordsPerChunk*spareSize)
	for offset := spareSize - 1; offset < len(codewords); offset += spareSize {
		codewords[offset] = 0
	}

	var logical uint64
	for _, region := range regions {
		if region.Role != samsung.RoleWBIN {
			continue
		}
		// Split WBIN regions skip factory-bad blocks. ELF offsets still refer
		// to the continuous logical stream inside the downloader package.
		for _, header := range headers {
			if header.Type != 1 || header.FileSize == 0 {
				continue
			}
			start := max(logical, uint64(header.Offset))
			end := min(logical+region.Size, uint64(header.Offset)+uint64(header.FileSize))
			if end <= start {
				continue
			}
			first := (region.Start + start - logical) / dataSize
			limit := (region.Start + end - logical + dataSize - 1) / dataSize
			for first < limit {
				count := min(limit-first, codewordsPerChunk)
				if err := spare.ProgramAt(codewords[:count*spareSize], int64(first*spareSize)); err != nil {
					return err
				}
				first += count
			}
		}
		logical += region.Size
	}
	config.Spare = spare
	return nil
}
