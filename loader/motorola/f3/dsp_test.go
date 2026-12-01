package f3

import (
	"github.com/mirusu400/aram-core/system"
	"testing"
)

func TestLEADDownloadsQualifiedPagesAndRunsPatch(t *testing.T) {
	d := &leadDSP{loader: true, program: map[uint32]uint16{}, data: map[uint32]uint16{}}
	put := func(off uint32, v uint16) {
		t.Helper()
		if err := d.Write(off, system.Width16, uint32(v)); err != nil {
			t.Fatal(err)
		}
	}
	block := func(page, addr uint16, words ...uint16) {
		t.Helper()
		for i, w := range words {
			put(uint32(i*2), w)
		}
		put(0xff8, page)
		put(0xffa, uint16(len(words)))
		put(0xffc, addr)
		put(dspMailbox, dspBlock)
	}
	put(0, 0)
	put(dspMailbox, dspSelect)
	block(0, 0x120, 0x76f8, 0x0801, 0x501f, 0xf073, 0xa302)
	block(1, 0x120, 0xf495)
	if d.program[0x10120] != 0xf495 || d.word(dspMailbox) != dspReady {
		t.Fatalf("program page upload %+v", d.DSPStatus)
	}
	block(5, 0x120)
	if d.DSPStatus != (DSPStatus{DownloadedWords: 6, Blocks: 2, PC: 0xa302, NeedsProgramROM: true}) ||
		d.word(2) != 0x501f || d.loader {
		t.Fatalf("launch %+v", d.DSPStatus)
	}
	if _, err := d.Read(0x100, system.Width16); err == nil {
		t.Fatal("returned DSP-owned data after missing instruction")
	}
}

func TestLEADRejectsUnknownHelperAndMalformedDownload(t *testing.T) {
	d := new(leadDSP)
	if err := d.resetLine(false); err != nil {
		t.Fatal(err)
	}
	d.setWord(0xffc, 0x1234)
	d.resetLine(true)
	if err := d.resetLine(false); err == nil || d.word(0xffc) != 0x1234 || d.word(dspMailbox) == dspReady {
		t.Fatal("accepted unrecognized helper or reset persistent shared RAM")
	}
	d.loader = true
	d.setWord(0xffa, 0x7f1)
	if err := d.Write(dspMailbox, system.Width16, dspBlock); err == nil || d.DownloadedWords != 0 {
		t.Fatal("oversized block accepted")
	}
}
