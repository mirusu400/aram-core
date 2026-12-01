package f3

import (
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func TestTritonBootTransactions(t *testing.T) {
	var d tritonI2C
	d.Reset()
	w := func(off uint32, v uint16) {
		t.Helper()
		if err := d.Write(off, system.Width16, uint32(v)); err != nil {
			t.Fatal(err)
		}
	}
	r := func(off uint32) uint16 {
		t.Helper()
		v, err := d.Read(off, system.Width16)
		if err != nil {
			t.Fatal(err)
		}
		return uint16(v)
	}
	// Original boot first sets the local and remote seven-bit addresses, then
	// writes (page-select, 0) with the low byte first and no STOP.
	w(0x12, 0x8000)
	w(0x14, 0x16)
	w(0x16, 0x2d)
	w(0x1a, 9)
	w(0x1c, 9)
	w(0x0c, 2)
	w(0x12, 0x8601)
	if r(4) != i2cBusBusy|i2cTXReady {
		t.Fatal("missing TX ready or bus busy")
	}
	w(0x0e, 0x00ff)
	w(4, 0x10)
	if r(4) != i2cBusBusy|i2cAccessReady || r(0xc) != 0 {
		t.Fatal("lost repeated-start ownership")
	}
	w(4, 0x1004)
	if r(4) != i2cBusBusy {
		t.Fatal("clearing ARDY also cleared live BB")
	}
	tx := func(count, word uint16, stop bool) {
		w(0x0c, count)
		ctrl := uint16(0x8601)
		if stop {
			ctrl |= i2cStop
		}
		w(0x12, ctrl)
		w(0x0e, word)
	}
	one := func(reg uint16) uint16 {
		tx(1, reg, false)
		w(0xc, 1)
		w(0x12, 0x8403)
		if r(4) != i2cBusBusy|i2cRXReady {
			t.Fatal("missing receive-ready flag")
		}
		b := r(0xe)
		if r(4) != i2cAccessReady|i2cSingleByte || r(0x12)&(i2cStart|i2cStop|i2cMaster) != 0 || r(0xc) != 1 {
			t.Fatal("single-byte STOP must release bus and reload the count")
		}
		w(2, i2cAccessReady)
		if r(6) != 3 || r(4) != 0 {
			t.Fatal("ARDY vector must clear SBD")
		}
		return b
	}
	tx(2, 0x99d0, true)
	if one(0xd0) != 0x99 {
		t.Fatal("register readback")
	}
	tx(2, 0x01ff, false)
	if one(0x1e) != 0x80 {
		t.Fatal("VBATOK status")
	}
	for _, address := range []uint16{0x03, 0x04, 0x0b, 0x0c} {
		if got := one(address); got != 1 {
			t.Fatalf("cold RTC date register %#x = %#x, want 1", address, got)
		}
	}
	if got := one(0x15); got != 0x27 {
		t.Fatalf("cold RTC reset length = %#x, want 0x27", got)
	}
	if one(0x11) != 0x80 || one(0x11) != 0x80 {
		t.Fatal("reading RTC status cleared the power-on reset indication")
	}
	tx(2, 0x7f11, true)
	if one(0x11) != 0x80 {
		t.Fatal("an unrelated RTC status write changed POWER_UP")
	}
	tx(2, 0x8011, true)
	if one(0x11) != 0 {
		t.Fatal("RTC status retained the acknowledged POWER_UP flag")
	}
	tx(2, 0x1235, false)
	tx(2, 0x3436, true)
	tx(1, 0x35, false)
	w(0xc, 2)
	w(0x12, 0x8403)
	if r(0xe) != 0x3412 {
		t.Fatal("packed receive byte order")
	}
	tx(2, 0x00ff, true)
	for _, address := range []uint16{0xf4, 0xf5} {
		d.chip.regs[0][0xf4], d.chip.regs[0][0xf5] = 0x20, 0x04
		tx(2, address, true) // The written byte is zero.
		if one(0xf4) != 0 || one(0xf5) != 0 {
			t.Fatalf("write to %#x failed to acknowledge both P1 interrupt banks", address)
		}
	}
	if one(0x35) != 0 {
		t.Fatal("register aliased another page")
	}
	d.Reset()
	if d.chip.regs[0][0xd0] != 0 || r(4) != 0 || r(0x12) != 0 {
		t.Fatal("reset left old data")
	}
}

func TestTritonMultipleDataWords(t *testing.T) {
	var d tritonI2C
	d.Reset()
	d.Write(0x16, system.Width16, 0x2d)
	d.Write(0x0c, system.Width16, 4)
	d.Write(0x12, system.Width16, 0x8603)
	if err := d.Write(0xe, system.Width16, 0xa1d0); err != nil {
		t.Fatal(err)
	}
	d.Write(4, system.Width16, i2cTXReady)
	if d.count != 2 || d.status != i2cBusBusy|i2cTXReady {
		t.Fatal("no next word")
	}
	if err := d.Write(0xe, system.Width16, 0xc3b2); err != nil {
		t.Fatal(err)
	}
	if got := d.chip.regs[0][0xd0:0xd3]; got[0] != 0xa1 || got[1] != 0xb2 || got[2] != 0xc3 {
		t.Fatalf("data: %x", got)
	}
}

func TestTritonControllerBoundaries(t *testing.T) {
	var d tritonI2C
	d.Reset()
	if got, _ := d.Read(0x1e, system.Width16); got != 0xa {
		t.Fatal("idle SDA/SCL")
	}
	if err := d.Write(0x1e, system.Width16, 0xb004); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.Read(0x1e, system.Width16); got != 0xb00c {
		t.Fatal("open-drain pin test")
	}
	if err := d.Write(0, system.Width16, 1); err == nil {
		t.Fatal("accepted unknown register")
	}
	if err := d.Write(0xe, system.Width16, 1); err == nil {
		t.Fatal("wrote DATA without a transfer")
	}
	if _, err := d.Read(0xe, system.Width16); err == nil {
		t.Fatal("read empty DATA")
	}
	d.Write(0xc, system.Width16, 1)
	if err := d.Write(0x12, system.Width16, 0x8603); err != nil {
		t.Fatal(err)
	}
	if d.status&i2cNACK == 0 || d.status&i2cBusBusy != 0 {
		t.Fatal("missing NACK at unpopulated address")
	}
	d.chip.page, d.chip.pointer = 1, 0xaa
	if _, err := d.chip.get(); err == nil {
		t.Fatal("unexpected unsupported power register")
	}
}
