package calypso

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestKeypadMatrixAndLevelInterrupt(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	var irq irqCapture
	c.ConnectCPU(&irq)
	write := func(bank *registerBank, offset uint32, value uint32) {
		t.Helper()
		if err := bank.Write(offset, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	check := func(rows, status, pending uint32) {
		t.Helper()
		for _, test := range []struct {
			bank               *registerBank
			offset, mask, want uint32
		}{
			{c.gpio, 0xa, 0x1f, rows}, {c.gpio, 0x16, 1, status}, {c.irq, 0, 1 << 8, pending},
		} {
			got, err := test.bank.Read(test.offset, system.Width16)
			if err != nil || got&test.mask != test.want {
				t.Fatalf("register %#x: %#x, want masked %#x, %v", test.bank.base+test.offset, got, test.want, err)
			}
		}
	}
	key := func(name string, pressed bool) {
		t.Helper()
		if err := c.SetKey(name, pressed); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Advance(52_000_000); err != nil {
		t.Fatal(err)
	}
	key("digit-1", true)    // column 3, row 0
	key("soft-right", true) // column 1, row 4
	check(31, 0, 0)         // all columns high at reset
	write(c.gpio, 0xc, 0x1d)
	check(15, 1, 1<<8)
	write(c.gpio, 0x18, 1)
	check(15, 1, 0) // peripheral mask does not alter sensed rows or source status
	write(c.gpio, 0xc, 0x15)
	check(14, 1, 0)
	write(c.gpio, 0x18, 0)
	write(c.irq, 8, 0xfeff)
	if !irq {
		t.Fatal("unmasked contact did not assert IRQ")
	}
	n, err := c.irq.Read(0x10, system.Width8)
	if err != nil || n != 8 {
		t.Fatalf("IRQ source %d: %v", n, err)
	}
	write(c.irq, 0, 0)
	check(14, 1, 1<<8)
	key("digit-1", false)
	check(15, 1, 1<<8)
	key("soft-right", false)
	check(31, 0, 0)
	write(c.irq, 0x14, 1)
	if irq {
		t.Fatal("IRQ stayed asserted after all contacts opened and IRQ agreement")
	}
	if err := c.SetKey("", true); err == nil {
		t.Fatal("accepted unwired contact")
	}
}

func TestKeypadPowerContactSurvivesMCUReset(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	if err := c.SetKey("end", true); err != nil {
		t.Fatal(err)
	}
	if err := c.Advance(52_000_000); err != nil {
		t.Fatal(err)
	}
	c.WatchdogReset()
	if err := c.gpio.Write(0xc, system.Width16, 0xf); err != nil {
		t.Fatal(err)
	}
	if c.iota.regs[0][31]&0x10 != 0 || c.gpio.values[0xa]&0x10 != 0 {
		t.Fatal("held power switch missing from PMIC or keypad after reset")
	}
	if err := c.SetKey("end", false); err != nil {
		t.Fatal(err)
	}
	if c.iota.regs[0][31]&0x10 == 0 || c.gpio.values[0xa]&0x10 == 0 {
		t.Fatal("open power switch still asserted")
	}
}
