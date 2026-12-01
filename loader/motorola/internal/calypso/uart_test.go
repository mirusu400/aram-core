package calypso

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestUARTBootBanks(t *testing.T) {
	u := NewUART()
	write := func(at uint32, width system.Width, v uint32) {
		t.Helper()
		if err := u.Write(at, width, v); err != nil {
			t.Fatal(err)
		}
	}
	read := func(at uint32, width system.Width, want uint32) {
		t.Helper()
		got, err := u.Read(at, width)
		if err != nil || got != want {
			t.Fatalf("offset %x: got %#x, %v; want %#x", at, got, err, want)
		}
	}
	read(8, system.Width8, 7)
	write(3, system.Width8, 0xbf)
	read(2, system.Width16, 0xbf00)
	write(2, system.Width16, 0xbf10)
	write(3, system.Width8, 0x80)
	write(2, system.Width8, 7)
	write(0, system.Width8, 7)
	write(1, system.Width8, 0)
	write(3, system.Width8, 3)
	write(8, system.Width8, 0)
	write(0, system.Width8, 0x55)
	read(5, system.Width8, 0x60)
	read(1, system.Width8, 0)
	read(2, system.Width8, 0xc1)
	write(1, system.Width8, 2)
	read(2, system.Width8, 0xc2)
	read(2, system.Width8, 0xc1)
	write(0, system.Width8, 0x55)
	read(2, system.Width8, 0xc2)
	write(3, system.Width8, 0xbf)
	read(0, system.Width8, 7)
	read(2, system.Width16, 0xbf10)
	read(0, system.Width32, 0xbf100007)
	write(3, system.Width8, 3)
	write(4, system.Width8, 0x40)
	write(6, system.Width8, 15)
	read(6, system.Width8, 15)
	write(4, system.Width8, 0x0f)
	read(6, system.Width8, 0) // MSR, not the trigger register
	write(7, system.Width8, 0xc0)
	read(7, system.Width8, 0xc0)
	write(0x10, system.Width8, 0)
	read(0, system.Width32, 0x03c10200)
	if err := u.Reset(); err != nil {
		t.Fatal(err)
	}
	read(2, system.Width8, 1)
	read(8, system.Width8, 7)
	if _, err := u.Read(2, system.Width16); err == nil {
		t.Fatal("halfword outside enhanced bank")
	}
	if err := u.Write(5, system.Width8, 0xff); err == nil {
		t.Fatal("writable status")
	}
	if _, err := u.Read(0x20, system.Width8); err == nil {
		t.Fatal("unknown register")
	}
}

func TestModemAutobaudTransmitter(t *testing.T) {
	u := NewModemUART()
	for _, w := range [][2]uint32{{8, 2}, {3, 3}, {1, 2}, {0, 0x44}} {
		if err := u.Write(w[0], system.Width8, w[1]); err != nil {
			t.Fatal(err)
		}
	}
	if status, err := u.Read(5, system.Width8); err != nil || status != 0x60 {
		t.Fatalf("TX status %#x, %v", status, err)
	}
	if cause, err := u.Read(2, system.Width8); err != nil || cause != 2 {
		t.Fatalf("THR interrupt %#x, %v", cause, err)
	}
}
