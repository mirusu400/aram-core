package v60s

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestKeypadPowerOnAndSharedSenseContacts(t *testing.T) {
	msm := &chipset{registerBank: newRegisterBank(msmRegisters)}
	board := &Board{msm: msm}
	msm.values[0x728] = 0xa0
	msm.values[0x72c] = 0x4000
	read := func(off uint32) uint32 {
		t.Helper()
		got, err := msm.Read(off, system.Width16)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	write := func(off, value uint32) {
		t.Helper()
		if err := msm.Write(off, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	set := func(id string, down bool) {
		t.Helper()
		if err := board.SetKey(id, down); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := read(0x728), read(0x72c); a != 0xbe || b != 0x401f {
		t.Fatalf("power-on GPIO = %#x/%#x", a, b)
	}
	if err := msm.Advance(powerOnHold); err != nil {
		t.Fatal(err)
	}
	if a := read(0x728); a != 0xbf {
		t.Fatalf("released power-on GPIO = %#x", a)
	}
	set("menu", true)
	if a, b := read(0x728), read(0x72c); a != 0xbb || b != 0x4017 {
		t.Fatalf("menu contacts = %#x/%#x", a, b)
	}
	if pending := read(0xc80); pending != keySenseIRQ {
		t.Fatalf("raw key pending = %#x", pending)
	}
	write(0xc80, keySenseIRQ)
	set("menu", true)
	set("digit-1", true)
	if a, b := read(0x728), read(0x72c); a != 0xbb || b != 0x4014 {
		t.Fatalf("simultaneous contacts = %#x/%#x", a, b)
	}
	set("menu", false)
	if a, b := read(0x728), read(0x72c); a != 0xbf || b != 0x401c {
		t.Fatalf("digit-1 contacts = %#x/%#x", a, b)
	}
	if pending := read(0xc80); pending != 0 {
		t.Fatalf("held key sent another edge: %#x", pending)
	}
	set("digit-1", false)
	set("ok", true)
	if a, b := read(0x728), read(0x72c); a != 0xb7 || b != 0x401b {
		t.Fatalf("select contacts = %#x/%#x", a, b)
	}
	set("ok", false)
	write(0xc80, keySenseIRQ)
	set("down", true)
	if pending := read(0xc80); pending != keySenseIRQ {
		t.Fatalf("next press missing from pending: %#x", pending)
	}
	if err := board.SetKey("", true); err == nil {
		t.Fatal("empty control accepted")
	}
	if err := msm.Reset(); err != nil {
		t.Fatal(err)
	}
	if a, b := read(0x728), read(0x72c); a != 0x1e || b != 0x1f {
		t.Fatalf("reset GPIO = %#x/%#x", a, b)
	}
}
