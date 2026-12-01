package f3

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestFlashBanksAndBlockCommands(t *testing.T) {
	f := newBootFlash()
	write := func(off, value uint32) {
		t.Helper()
		if err := f.Write(off, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	check := func(off, want uint32) {
		t.Helper()
		got, err := f.Read(off, system.Width16)
		if err != nil || got != want {
			t.Fatalf("word at %#x = %#x, %v; want %#x", off, got, err, want)
		}
	}
	write(0xaaaa, 0xaa)
	write(flashBusAddress(f3FlashBase+0x5555, 2)-f3FlashBase, 0x55)
	write(0xaaaa, 0x90)
	check(0, 0x20)
	check(2, 0x8823)
	check(4, 1)
	check(0x80000, 0xffff)
	write(0x80000, 0x98)
	check(0x80020, 'Q')
	check(0x80022, 'R')
	check(0x80024, 'Y')
	write(0, 0xff)
	const block = 0x40000
	write(block, 0x40)
	write(block, 0x1234)
	check(block, 0x92) // protected
	write(block, 0x50)
	write(block, 0x60)
	write(block, 0xd0)
	write(block, 0x40)
	write(block, 0x1234)
	check(block, 0x80)
	write(block, 0xff)
	check(block, 0x1234)
	write(block, 0x40)
	write(block, 0xffff)
	check(block, 0x90) // setting a programmed bit
	write(block, 0x50)
	write(block, 0x20)
	write(block, 0xd0)
	write(block, 0xff)
	check(block, 0xffff)
	check(0x80024, 'Y') // other bank retained its read mode

	const smallBlock = f3FlashSize - 2*(8<<10)
	f.data[smallBlock-2], f.data[smallBlock], f.data[smallBlock+(8<<10)] = 0, 0, 0
	write(smallBlock, 0x60)
	write(smallBlock, 0xd0)
	write(smallBlock, 0x20)
	write(smallBlock, 0xd0)
	write(smallBlock, 0xff)
	check(smallBlock-2, 0xff00)
	check(smallBlock, 0xffff)
	check(smallBlock+(8<<10), 0xff00)
}

func TestDRPLoader(t *testing.T) {
	d := &drpLoader{words: make(map[uint32]uint16)}
	if v, err := d.Read(4, system.Width16); err != nil || v != 3 {
		t.Fatalf("DRP2_ID_1L = %#x, %v", v, err)
	}
	if v, err := d.Read(0x1e04, system.Width16); err != nil || v&1 != 0 {
		t.Fatalf("EFUSE0L = %#x, %v", v, err)
	}
	if err := d.Write(0x50a, system.Width16, 0x1234); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Read(0x50a, system.Width16); err != nil || v != 0x1234 {
		t.Fatalf("script pointer = %#x, %v", v, err)
	}
	if err := d.Write(0x500, system.Width16, 0x81); err == nil {
		t.Fatal("unimplemented sequencer started")
	}
	if _, err := d.Read(0x30, system.Width16); err == nil {
		t.Fatal("undefined register returned data")
	}
}

func TestFlashProtectionRegister(t *testing.T) {
	f := newBootFlash()
	const bank = 0x80000
	if err := f.Write(bank, system.Width16, 0x90); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		off   uint32
		width system.Width
		want  uint32
	}{
		{bank + 0x100, system.Width16, 2}, {bank + 0x101, system.Width8, 0},
		{0x100, system.Width16, 0xffff},
	} {
		got, err := f.Read(tc.off, tc.width)
		if err != nil || got != tc.want {
			t.Fatalf("offset %#x: got %#x, want %#x, err=%v", tc.off, got, tc.want, err)
		}
	}
	for _, off := range []uint32{bank + 0x102, bank + 0x108, bank + 0x10a, bank + 0x118, bank + 0x11a} {
		if _, err := f.Read(off, system.Width16); err == nil {
			t.Fatalf("no source for signature at %#x", off)
		}
	}
}
