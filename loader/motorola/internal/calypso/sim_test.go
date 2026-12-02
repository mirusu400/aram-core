package calypso

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestSIMRegulatorAndReset(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	d := c.sim
	chip := c.iota
	chip.page = 1
	send := func(value uint16) {
		t.Helper()
		if err := chip.command(value<<6 | 23<<1); err != nil {
			t.Fatal(err)
		}
	}
	send(0xf) // SIMRSU cannot be set by software
	if chip.regs[1][23] != 0xb {
		t.Fatal("premature regulator status")
	}
	c.Advance(10_399)
	if chip.regs[1][23]&4 != 0 {
		t.Fatal("regulator settled early")
	}
	c.Advance(1)
	if chip.regs[1][23] != 0xf {
		t.Fatal("regulator never reached programmed voltage")
	}
	write := func(off uint32, v uint32) {
		t.Helper()
		if err := d.Write(off, system.Width16, v); err != nil {
			t.Fatal(err)
		}
	}
	read := func(off uint32) uint32 {
		t.Helper()
		v, err := d.Read(off, system.Width16)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	write(0, 0x10)
	write(14, 0)
	write(4, 0x308)
	write(4, 0x708)
	c.Advance(40_000 * 16)
	if read(8) != simNoATR || read(8) != 0 || c.pending&(1<<6) == 0 {
		t.Fatal("empty socket did not issue no-ATR IRQ")
	}
	c.ConnectSIM(NewOfflineSIM())
	write(4, 0x308)
	write(4, 0x708)
	c.Advance(8_000 * 16)
	if read(8) != simRX || read(10) != 0x13b {
		t.Fatal("missing direct-convention ATR byte")
	}
	c.Advance(d.characterTime())
	if read(10) != 0x100 || read(2)&8 == 0 || read(8) != 0 {
		t.Fatal("ATR FIFO did not drain")
	}
	send(4)
	if chip.regs[1][23] != 0 {
		t.Fatal("regulator good after power off")
	}
	write(4, 0x308)
	write(4, 0x708)
	c.Advance(40_000 * 16)
	if read(8) != simNoATR {
		t.Fatal("unpowered card sent an ATR")
	}
}

func TestOfflineSIMFileTreeAndT0(t *testing.T) {
	c := NewOfflineSIM()
	exchange := func(in, want []byte) {
		t.Helper()
		var got []byte
		for _, v := range in {
			got = append(got, c.exchangeByte(v)...)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%x: got %x, want %x", in, got, want)
		}
	}
	selectID := func(id uint16, status ...byte) {
		t.Helper()
		exchange([]byte{0xa0, 0xa4, 0, 0, 2}, []byte{0xa4})
		exchange([]byte{byte(id >> 8), byte(id)}, status)
	}
	selectID(0x6f07, 0x94, 4) // EF is not under MF
	selectID(0x7f20, 0x9f, 22)
	info := c.fileInfo(gsmDirectory)
	if info[13]&0x30 != 0x30 {
		t.Fatal("test SIM does not support 1.8 V")
	}
	selectID(0x6f07, 0x9f, 15)
	exchange([]byte{0xa0, 0xb0, 0, 0, 9}, []byte{0xb0, 8, 9, 0x10, 0x10, 0, 0, 0, 0, 0x10, 0x90, 0})
	selectID(0x6f7b, 0x9f, 15)
	exchange([]byte{0xa0, 0xd6, 0, 1, 2, 0x00, 0xf1}, []byte{0xd6, 0x90, 0})
	c.reset()
	selectID(gsmDirectory, 0x9f, 22)
	selectID(0x6f7b, 0x9f, 15)
	exchange([]byte{0xa0, 0xb0, 0, 1, 2}, []byte{0xb0, 0x00, 0xf1, 0x90, 0})
	exchange([]byte{0xa0, 0x88, 0, 0, 16}, []byte{0x6d, 0}) // no subscriber authentication application
}
