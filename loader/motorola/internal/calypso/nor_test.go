package calypso

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

func TestC155FlashPartitions(t *testing.T) {
	source := bytes.Repeat([]byte{0xff}, 8<<20)
	source[0], source[1] = 0x71, 0x47
	n, err := NewC155NOR(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []uint32{0x60, 0xd0, 0x50, 0x40, 0x0210} {
		if err := n.Write(0x7e0000, system.Width16, c); err != nil {
			t.Fatal(err)
		}
	}
	for at, want := range map[uint32]uint32{0: 0x4771, 0x7e0000: 0x80} {
		got, err := n.Read(at, system.Width16)
		if err != nil || got != want {
			t.Fatalf("at %#x got %#x %v", at, got, err)
		}
	}
	for at, want := range map[uint32]uint32{0x3fff: 0x2000, 0xffff: 0x2000, 0x10000: 0x10000, 0x7fe000: 0x10000} {
		_, sz := n.block(at)
		if sz != want {
			t.Fatalf("wrong block size %#x for %#x", sz, at)
		}
	}
}

func TestC139NORBootProgram(t *testing.T) {
	const addr = 0x370004
	source := bytes.Repeat([]byte{0xff}, 4<<20)
	n, err := NewNOR(source)
	if err != nil {
		t.Fatal(err)
	}
	bus := system.NewBus()
	if err := bus.MapXIP("boot", 0, uint32(len(source)), n); err != nil {
		t.Fatal(err)
	}
	if err := bus.MapXIP("mirror", 0x3000000, uint32(len(source)), n); err != nil {
		t.Fatal(err)
	}
	write := func(at, v uint32) {
		t.Helper()
		if err := bus.Write(at, []byte{byte(v), byte(v >> 8)}, cpu.PermissionWrite); err != nil {
			t.Fatal(err)
		}
	}
	read := func(at uint32, want uint16) {
		t.Helper()
		var word [2]byte
		if err := bus.Read(at, word[:], cpu.PermissionExecute); err != nil || word != [2]byte{byte(want), byte(want >> 8)} {
			t.Fatalf("at %#x got %x, %v; want %#x", at, word, err, want)
		}
	}
	write(addr, 0x40)
	write(addr, 0)
	read(addr, 0x92)
	write(addr, 0x60)
	write(addr, 0xd0)
	write(addr, 0x50)
	write(addr, 0x40)
	write(addr, 0x0210)
	read(addr, 0x80)
	write(addr, 0xff)
	read(0x3000000+addr, 0x0210)
	if source[addr] != 0xff {
		t.Fatal("guest changed firmware input")
	}
	if err := bus.Reset(); err != nil {
		t.Fatal(err)
	}
	read(addr, 0x0210)
	write(addr, 0x20)
	write(addr, 0xd0)
	read(addr, 0xa2)
	write(addr, 0x60)
	write(addr, 0xd0)
	write(addr, 0x50)
	write(addr, 0x40)
	write(addr, 0xffff)
	read(addr, 0x90)
	write(addr, 0x50)
	write(addr, 0x20)
	write(addr, 0xd0)
	write(addr, 0xff)
	read(addr, 0xffff)
	if _, err := NewNOR(make([]byte, 8<<20)); err == nil {
		t.Fatal("unidentified chip accepted")
	}
	if err := n.Write(0x3fc000, system.Width8, 0x60); err != nil {
		t.Fatal(err)
	}
	if err := n.Write(0x3fc000, system.Width8, 0xd0); err != nil {
		t.Fatal(err)
	}
	if !n.unlocked[0x3fc000] {
		t.Fatal("byte unlock did not select parameter block")
	}
	if err := n.Write(addr+1, system.Width8, 0xff); err == nil {
		t.Fatal("high-lane command accepted")
	}
}
