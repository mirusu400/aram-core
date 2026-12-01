package f3

import (
	"github.com/mirusu400/aram-core/system"
	"testing"
)

func TestReleasedLoCostoKeyboard(t *testing.T) {
	var k locoKeypad
	k.Reset()
	for off, want := range map[uint32]uint32{0: 0x1f, 8: 0, 10: 0, 12: 7, 14: 0, 16: 0x1f, 18: 0x1f, 20: 0, 22: 0, 24: 0} {
		v, err := k.Read(off, system.Width16)
		if err != nil || v != want {
			t.Fatalf("keypad %#x = %#x, %v", off, v, err)
		}
	}
	k.Write(12, system.Width16, 0)
	k.Write(10, system.Width16, 7)
	if v, _ := k.Read(8, system.Width16); v != 0 {
		t.Fatal("unpressed keyboard raised interrupt")
	}
	if _, err := k.Read(2, system.Width16); err == nil {
		t.Fatal("read of write-only timer")
	}
}
func TestLoCostoWatchdogCountdownAndDisable(t *testing.T) {
	var w locoWatchdog
	w.Reset()
	w.Advance(123)
	w.Write(2, system.Width16, 0xffff)
	if w.ticks != 65536*watchdogTicksPerCount-123 {
		t.Fatal("first equal feed refreshed watchdog")
	}
	w.Write(4, system.Width16, 0xf5)
	if err := w.Write(4, system.Width16, 0xa0); err != nil || w.active {
		t.Fatal(err)
	}
	if err := w.Advance(1 << 32); err != nil {
		t.Fatal("disabled watchdog fired")
	}
	w.Write(4, system.Width16, 0x8000)
	if v, _ := w.Read(2, system.Width16); v != 0xffff {
		t.Fatal("re-enable did not reload")
	}
	w.Advance(4 * 14 * 3)
	w.Write(2, system.Width16, 1)
	if err := w.Advance(watchdogTicksPerCount); err != nil {
		t.Fatal(err)
	}
	w.Write(2, system.Width16, 1)
	if v, _ := w.Read(2, system.Width16); v != 0 {
		t.Fatal("same-value feed extended watchdog")
	}
	if err := w.Advance(watchdogTicksPerCount); err == nil {
		t.Fatal("watchdog did not assert reset")
	}
	w.Reset()
	w.Write(4, system.Width16, 0xf5)
	if err := w.Write(4, system.Width16, 0xfe); err == nil {
		t.Fatal("invalid disable key sequence")
	}
}
