package calypso

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestMelodyPortGPIOSelectAndIdle(t *testing.T) {
	gpio := &registerBank{values: make(map[uint16]uint16)}
	p := &melodyPort{gpio: gpio}
	if err := p.Write(0, system.Width16, 0xd6); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Read(0, system.Width8); err == nil {
		t.Fatal("read the index pin as data")
	}
	gpio.values[2] = 1 << 8
	if err := p.Write(0, system.Width16, 1); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Read(0, system.Width8); err != nil || got != 0 {
		t.Fatalf("idle IRQ: %#x %v", got, err)
	}
	gpio.values[2] = 0
	if err := p.Write(0, system.Width16, 0xf2); err != nil {
		t.Fatal(err)
	}
	gpio.values[2] = 1 << 8
	if err := p.Write(0, system.Width16, 4); err != nil || p.config[0xf2] != 4 {
		t.Fatal("setup write lost")
	}
	if err := p.Write(0, system.Width16, 0xff); err == nil {
		t.Fatal("unmodeled setup accepted")
	}
	if err := p.Reset(); err != nil || p.index != 0 || p.config[0xf2] != 0 {
		t.Fatal("stale register after reset")
	}
}

func TestModemAutobaud(t *testing.T) {
	m := NewModemUART()
	if err := m.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := m.Write(8, system.Width8, 2); err != nil {
		t.Fatal(err)
	}
	if NewUART().Write(8, system.Width8, 2) == nil {
		t.Fatal("IrDA accepted modem mode")
	}
}

func TestGEAIdleReset(t *testing.T) {
	b := &registerBank{base: 0xffffc000, defs: []halfword{{0, 3, 0x3f}}}
	if err := b.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := b.Write(0, system.Width16, 8); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Read(0, system.Width16); err != nil || got != 11 {
		t.Fatalf("clocked reset returned %#x: %v", got, err)
	}
	if err := b.Write(0, system.Width16, 12); err == nil {
		t.Fatal("GEA accepted a processing request")
	}
}
