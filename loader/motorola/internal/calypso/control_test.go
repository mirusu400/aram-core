package calypso

import (
	"errors"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
	"testing"
)

type irqCapture bool

func (s *irqCapture) SetInterruptLine(line cpu.InterruptLine, on bool) error {
	if line == cpu.InterruptIRQ {
		*s = irqCapture(on)
	}
	return nil
}
func TestBoardClockKeyAndFrameInterrupt(t *testing.T) {
	clock := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), clock); err != nil {
		t.Fatal(err)
	}
	var irq irqCapture
	clock.ConnectCPU(&irq)
	rows := func(col uint16) uint32 {
		t.Helper()
		if err := clock.gpio.Write(0xc, system.Width16, uint32(col)); err != nil {
			t.Fatal(err)
		}
		value, err := clock.gpio.Read(0xa, system.Width8)
		if err != nil {
			t.Fatal(err)
		}
		return value & 31
	}
	if rows(31) != 31 || rows(15) != 15 {
		t.Fatal("incorrect power matrix contact")
	}
	clock.tpu.control = 0x400
	if err := clock.Advance(240000); err != nil {
		t.Fatal(err)
	}
	if irq {
		t.Fatal("masked frame IRQ")
	}
	if err := clock.irq.Write(8, system.Width16, 0xffef); err != nil {
		t.Fatal(err)
	}
	if !irq {
		t.Fatal("frame was not latched while masked")
	}
	code, err := clock.irq.Read(0x10, system.Width8)
	if err != nil || code != 4 {
		t.Fatalf("active IRQ %d, %v", code, err)
	}
	if err = clock.irq.Write(0x14, system.Width8, 1); err != nil {
		t.Fatal(err)
	}
	if irq {
		t.Fatal("acknowledged IRQ remains asserted")
	}
	if err = clock.Advance(52_000_000); err != nil {
		t.Fatal(err)
	}
	if rows(15) != 31 {
		t.Fatal("power contact remained closed")
	}
}
func TestBootTimerOneShotAndReload(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	tim := c.timers[1]
	for _, ctrl := range []uint32{0x21, 0x23} {
		tim.Write(0, system.Width16, 0)
		tim.Write(2, system.Width16, 3)
		tim.Write(0, system.Width16, ctrl)
		c.Advance(16)
		if got := tim.values[4]; got != 1 {
			t.Fatalf("counter at 2 ticks = %d", got)
		}
		c.Advance(16)
		if c.pending&(1<<2) == 0 {
			t.Fatal("timer interrupt missing")
		}
		if ctrl == 0x21 && tim.values[0]&1 != 0 || ctrl == 0x23 && tim.values[4] != 3 {
			t.Fatal("reload or one-shot state incorrect")
		}
		c.pending = 0
	}
}
func TestExternalCS3NeedsConfiguredBus(t *testing.T) {
	mem := &registerBank{values: map[uint16]uint16{6: 0x283}}
	pins := &registerBank{values: map[uint16]uint16{6: 8}}
	d := externalCS3{mem: mem, pins: pins}
	// This device accepts the observed 16-bit transfer on a 16-bit chip select.
	if err := d.Write(0, system.Width16, 0x1234); err == nil {
		t.Fatal("unexpected 16-bit device width")
	}
	mem.values[6] = 0x2a3
	if err := d.Write(0, system.Width16, 0x1234); err != nil || d.data != 0x1234 {
		t.Fatalf("raw bus output=%x, %v", d.data, err)
	}
	mem.values[0x10] = 4
	if err := d.Write(0, system.Width16, 0); err == nil {
		t.Fatal("completed a ready-driven cycle")
	}
	if _, err := d.Read(0, system.Width16); err == nil {
		t.Fatal("invented external input")
	}
}

func TestWatchdogResetAndColdPower(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	c.Advance(52_000_000)
	write := func(key uint32) error { return c.wdog.Write(4, system.Width16, key) }
	if err := write(0x80f5); err != nil {
		t.Fatal(err)
	}
	if err := write(0xa0); err != nil || c.wdog.values[4] != 0 {
		t.Fatalf("disable sequence failed: %v", err)
	}
	if err := write(0x80f5); err != nil {
		t.Fatal(err)
	}
	if err := write(0x80f5); !errors.Is(err, ErrWatchdogReset) {
		t.Fatalf("failed second key: %v", err)
	}
	c.WatchdogReset()
	if c.resetControl.values[4]&8 == 0 || c.gpio.powerKey || c.wdog.values[4] != 0x8000 {
		t.Fatal("watchdog reset cause, key, or watchdog enable was incorrect")
	}
}
func TestInterruptWriteZeroClearsOnlySelectedEdges(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	c.pending = 0x14
	if err := c.irq.Write(0, system.Width16, 4); err != nil || c.pending != 4 {
		t.Fatalf("pending %#x, %v", c.pending, err)
	}
}

func TestIRQRestoresClockEnable(t *testing.T) {
	c := NewBootClock(NewIotaSPI())
	if err := MapBootControls(system.NewBus(), c); err != nil {
		t.Fatal(err)
	}
	var line irqCapture
	c.ConnectCPU(&line)
	if err := c.resetControl.Write(0, system.Width16, 0x1080); err != nil || c.resetControl.values[0]&1 != 0 {
		t.Fatalf("clock enable after BIG_SLEEP: %v", err)
	}
	c.pending = 1 << 4
	if err := c.irq.Write(8, system.Width16, 0xffef); err != nil || c.resetControl.values[0]&1 == 0 || !line {
		t.Fatalf("IRQ failed to restore clock: %v", err)
	}
}

func TestWatchdogClockDivider(t *testing.T) {
	for _, tc := range []struct {
		name     string
		watchdog bool
		ptv      uint16
		cycles   uint64
	}{
		{"ordinary timer", false, 0, 112}, {"prescaled timer", false, 2, 448}, {"watchdog uses fixed divider", true, 0, 14336},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewBootClock(NewIotaSPI())
			if err := MapBootControls(system.NewBus(), c); err != nil {
				t.Fatal(err)
			}
			if !tc.watchdog {
				for _, key := range []uint32{0xf5, 0xa0} {
					if err := c.wdog.Write(4, system.Width16, key); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := c.wdog.Write(2, system.Width16, 1); err != nil {
				t.Fatal(err)
			}
			if err := c.wdog.Write(0, system.Width16, 0x80|uint32(tc.ptv)<<9); err != nil {
				t.Fatal(err)
			}
			if err := c.Advance(tc.cycles - 1); err != nil || c.wdog.values[2] != 1 {
				t.Fatalf("early tick: %v %#x", err, c.wdog.values[2])
			}
			if err := c.Advance(1); err != nil || c.wdog.values[2] != 0 {
				t.Fatalf("first tick: %v %#x", err, c.wdog.values[2])
			}
			err := c.Advance(tc.cycles)
			if tc.watchdog {
				if !errors.Is(err, ErrWatchdogReset) {
					t.Fatalf("reset on timeout: %v", err)
				}
			} else if err != nil || c.pending&1 == 0 || c.wdog.values[0]&0x80 != 0 {
				t.Fatalf("one-shot timer: %v %#x %#x", err, c.pending, c.wdog.values[0])
			}
		})
	}
}
