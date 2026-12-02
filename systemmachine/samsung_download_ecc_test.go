package systemmachine

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/loader/samsung"
	"github.com/mirusu400/aram-core/system"
)

func TestSamsungDownloadECCSurvivesColdBootAndHonorsErase(t *testing.T) {
	const capacity = 0x80000
	const blockSize = 0x20000
	config := system.Qualcomm8BitNANDConfig(2048, blockSize, 0x98ca, system.NewStatusSignal())
	config.Capacity = capacity
	config.ReportErasedECCCodewords = true
	regions := []samsung.FlashRegion{
		{Role: samsung.RoleWBIN, Start: 0, Size: blockSize},
		{Role: samsung.RoleWBIN, Start: 2 * blockSize, Size: blockSize},
	}
	// A segment crosses a factory-bad block. Its last source byte is in the
	// second codeword of the first remapped page.
	headers := []samsung.ELF32ProgramHeader{{Type: 1, Offset: blockSize - 512, FileSize: 1025}}
	const identity = "dc18"
	check(t, samsungDownloadECC(&config, regions, headers, identity))
	data, err := system.NewErasedCOWFlash(capacity, blockSize, identity)
	check(t, err)
	newNAND := func() *system.QualcommNAND {
		nand, err := system.NewQualcommNAND(data, config)
		check(t, err)
		return nand
	}
	checkPage := func(nand *system.QualcommNAND, page uint64, programmed ...int) {
		t.Helper()
		want := bytes.Repeat([]byte{0xff}, 64)
		for _, codeword := range programmed {
			want[16*codeword+15] = 0
		}
		got := make([]byte, 64)
		check(t, nand.ReadSparePage(got, page))
		if !bytes.Equal(got, want) {
			t.Fatalf("page %#x spare = %x, want %x", page, got, want)
		}
	}
	nand := newNAND()
	checkPage(nand, 63, 3)
	checkPage(nand, 64)
	checkPage(nand, 128, 0, 1)
	checkPage(nand, 129)
	check(t, nand.EraseSpareBlock(2))
	state, err := nand.SaveState()
	check(t, err)
	cold := newNAND()
	check(t, cold.LoadState(state))
	checkPage(cold, 63, 3)
	checkPage(cold, 128)
}
