package v60s

import (
	"github.com/mirusu400/aram-core/system"
	"testing"
)

func TestSerialTransactionsAndBatteryIdle(t *testing.T) {
	c := &chipset{registerBank: newRegisterBank(msmRegisters)}
	write := func(offset uint32, value uint32) {
		t.Helper()
		if err := c.Write(offset, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	write(0xdc4, 2)
	write(0xdcc, 0x0357)
	write(0xdd0, 1)
	if c.values[0xc84]&1 == 0 {
		t.Fatal("missing SBI interrupt")
	}
	write(0xc84, 1)
	if c.values[0xc84]&1 != 0 {
		t.Fatal("SBI interrupt still pending")
	}
	write(0xdcc, 0x8300)
	write(0xdd0, 1)
	if value, err := c.Read(0xdcc, system.Width16); err != nil || value != 0x57 {
		t.Fatalf("SBI readback: %#x, %v", value, err)
	}
	h := &handsetIO{newRegisterBank(handsetRegisters)}
	if err := h.Write(0x22, system.Width8, 0xf0); err != nil {
		t.Fatal(err)
	}
	if value, err := h.Read(0x22, system.Width8); err != nil || value != 0xb8 {
		t.Fatalf("battery command strobes with no device: %#x, %v", value, err)
	}
	if value, err := h.Read(0x22, system.Width8); err != nil || value != 8 {
		t.Fatalf("empty battery bus: %#x, %v", value, err)
	}
}
