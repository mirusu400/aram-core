package calypso

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestIotaMCUPort(t *testing.T) {
	d := NewIotaSPI()
	write := func(offset, value uint32) {
		t.Helper()
		if err := d.Write(offset, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	read := func(offset, want uint32) {
		t.Helper()
		got, err := d.Read(offset, system.Width16)
		if err != nil || got != want {
			t.Fatalf("register %#x: got %#x, %v; want %#x", offset, got, err, want)
		}
	}
	send := func(word, control uint32) {
		t.Helper()
		write(0xa, word)
		write(4, control)
		read(6, control&3)
	}
	const read16, write16 = 0x3d, 0x3e
	write(0, 0x31)
	write(2, 1)
	send(1<<6|2, write16) // USP page 0
	// Vbat and the other ADC channel outputs are read-only.
	for addr := uint32(15); addr <= 22; addr++ {
		send(0x155<<6|addr<<1, write16)
		send(addr<<1|1, read16)
		send(addr<<1|1, read16)
		read(0xc, 0)
	}
	send(31<<1|1, read16)
	read(0xc, 0)
	send(31<<1|1, read16)
	read(0xc, 0x21<<6)
	d.SetPowerKey(false)
	send(31<<1|1, read16)
	read(0xc, 0x21<<6)
	send(31<<1|1, read16)
	read(0xc, 0x31<<6)
	send(2<<6|2, write16) // page 1
	send(1<<6|19<<1, write16)
	send(0x1b<<6|20<<1, write16)
	send(0x10<<6|2, write16)
	send(7<<6|30<<1, write16)
	if d.testTrim != 7 {
		t.Fatal("trim not stored on its own page")
	}
	send(1<<6|2, write16)
	write(0xa, 1<<6|30<<1)
	if err := d.Write(4, system.Width16, write16); err == nil {
		t.Fatal("board ran through a requested power off")
	}
	write(0xa, 0x10<<6|2)
	if err := d.Reset(); err != nil {
		t.Fatal(err)
	}
	write(0, 0x31)
	write(0xa, 0x10<<6|2)
	if err := d.Write(4, system.Width16, write16); err == nil {
		t.Fatal("private trim page accessible after reset")
	}
	if err := d.Write(4, system.Width16, 0xbe); err == nil {
		t.Fatal("unconnected slave answered")
	}
	if _, err := d.Read(0xc, system.Width32); err == nil {
		t.Fatal("unsupported transfer width")
	}
}

func TestIotaAuxDAC(t *testing.T) {
	d := NewIotaSPI()
	if err := d.command(12<<1 | 0x2a5<<6); err != nil {
		t.Fatal(err)
	}
	if err := d.command(12<<1 | 1); err != nil || d.nextRX != 0x2a5<<6 {
		t.Fatalf("10-bit DAC readback = %#x, %v", d.nextRX, err)
	}
}

func TestIotaAFCAndRegulatorSleep(t *testing.T) {
	d := NewIotaSPI()
	write := func(addr, value uint16) {
		t.Helper()
		if err := d.command(value<<6 | addr<<1); err != nil {
			t.Fatal(err)
		}
	}
	read := func(addr, want uint16) {
		t.Helper()
		if err := d.command(addr<<1 | 1); err != nil || d.nextRX>>6 != want {
			t.Fatalf("page %d reg %d: got %#x, %v; want %#x", d.page, addr, d.nextRX>>6, err, want)
		}
	}
	write(1, 2)
	write(22, 0x13)
	read(22, 0) // the serial port cannot write AFCOUT until AFCBYP is set
	write(21, 0x3ff)
	read(21, 7)
	write(22, 0x3a5)
	write(1, 0) // no page select strobe
	read(22, 0xa5)
	write(1, 1)
	write(8, 0x3fd)
	write(7, 0x3bb)
	read(8, 5)
	read(7, 0x3bb)
	write(30, 2)
	read(30, 2)
	read(31, 0x21) // the power-on cause survives low-power operation
	write(30, 0)
	read(30, 0)
}
