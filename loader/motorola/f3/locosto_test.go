package f3

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestLoCostoClockAndGPIO(t *testing.T) {
	d := &resetRegisters{base: 0xffff9800, latched: make(map[uint32]uint32)}
	for _, tc := range []struct{ write, read uint32 }{{0x2003, 0x2002}, {0x2412, 0x2413}, {0x2402, 0x2402}} {
		if err := d.Write(0, system.Width16, tc.write); err != nil {
			t.Fatal(err)
		}
		if v, err := d.Read(0, system.Width16); err != nil || v != tc.read {
			t.Fatalf("clock read %x, %v", v, err)
		}
	}
	if _, err := d.Read(0, system.Width32); err == nil {
		t.Fatal("accepted wide clock access")
	}
	d.base = 0xfffe4800
	if err := d.Write(4, system.Width16, 0xfffe); err != nil {
		t.Fatal(err)
	}
	if err := d.Write(2, system.Width16, 3); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Read(0, system.Width16); err != nil || v != 1 {
		t.Fatalf("GPIO inputs %x, %v", v, err)
	}
	if _, err := d.Read(0x12, system.Width16); err == nil {
		t.Fatal("undefined GPIO register was readable")
	}
}

func TestLoCostoConfigHalfwordAliases(t *testing.T) {
	d := &resetRegisters{base: 0xfffef01c, latched: make(map[uint32]uint32)}
	d.Reset()
	if v, err := d.Read(0, system.Width32); err != nil || v != 4<<16 {
		t.Fatalf("SIM power-down: %#x, %v", v, err)
	}
	if err := d.Write(0, system.Width32, 0x00051234); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Read(2, system.Width16); err != nil || v != 5 {
		t.Fatalf("upper half: %#x, %v", v, err)
	}
	d.Write(2, system.Width16, 7)
	if v, _ := d.Read(0, system.Width32); v != 0x71234 {
		t.Fatalf("combined value %#x", v)
	}
}

func TestLoCostoWatchdogAndDMAReset(t *testing.T) {
	w := new(locoWatchdog)
	w.Reset()
	if err := w.Write(4, system.Width16, 0xa0); err == nil {
		t.Fatal("accepted watchdog disable without first key")
	}
	for _, v := range []uint32{0xf5, 0xa0} {
		if err := w.Write(4, system.Width16, v); err != nil {
			t.Fatal(err)
		}
	}
	d := &resetRegisters{base: 0xffffe800, latched: make(map[uint32]uint32)}
	if err := d.Write(0x408, system.Width16, 0x3f); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Read(0x408, system.Width16); err != nil || v != 0 {
		t.Fatalf("DMA reset still asserted: %#x, %v", v, err)
	}
	if err := d.Write(0x408, system.Width16, 0x40); err == nil {
		t.Fatal("accepted invalid DMA channel")
	}
}
