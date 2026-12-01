package f3

import (
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
	"testing"
)

type irqRecorder [2]bool

func (r *irqRecorder) SetInterruptLine(line cpu.InterruptLine, high bool) error {
	if line == cpu.InterruptFIQ {
		r[1] = high
	} else {
		r[0] = high
	}
	return nil
}

func TestLoCostoInterruptPriorityAndAgreement(t *testing.T) {
	c := locoClock{}
	var lines irqRecorder
	c.ConnectCPU(&lines)
	if err := c.Reset(); err != nil {
		t.Fatal(err)
	}
	write := func(off uint32, v uint32) {
		t.Helper()
		if err := c.Write(off, system.Width16, v); err != nil {
			t.Fatal(err)
		}
	}
	read := func(off uint32) uint32 {
		t.Helper()
		v, err := c.Read(off, system.Width16)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	write(0x20+2*4, 2)
	write(0x20+2*5, 2|4)
	write(0x20+2*12, 1)
	for _, src := range []uint{5, 4, 12} {
		if err := c.setInput(src, true); err != nil {
			t.Fatal(err)
		}
	}
	if lines != [2]bool{} {
		t.Fatal(lines)
	}
	write(8, 0xffff&^(1<<4|1<<5|1<<12))
	if lines != [2]bool{true, true} || read(0x10) != 4 || read(0x12) != 12 {
		t.Fatal(lines)
	}
	write(0x14, 1)
	if read(0x10) != 5 {
		t.Fatal("IRQ priority/edge acknowledgement")
	}
	write(0x14, 1)
	if lines != [2]bool{false, true} {
		t.Fatal(lines)
	}
	if err := c.setInput(12, false); err != nil {
		t.Fatal(err)
	}
	write(0x14, 2)
	if lines != [2]bool{} {
		t.Fatal(lines)
	}
}
func TestLoCostoTimingUnitRequiresBothInterruptMasks(t *testing.T) {
	c := locoClock{tpu: &timingUnit{}, drp: &drpLoader{}}
	var lines irqRecorder
	c.ConnectCPU(&lines)
	c.Reset()
	c.tpu.Reset()
	c.tpu.ctrl = 0x400
	c.Write(0x28, system.Width16, 2)
	c.Write(8, system.Width16, 0xffef)
	if err := c.Advance(mcuFrameTicks); err != nil || lines[0] {
		t.Fatalf("masked frame line %v, err %v", lines, err)
	}
	c.tpu.Write(2, system.Width16, 6)
	if !c.CanProveReadOnly(5) || c.CanProveReadOnly(mcuFrameTicks) {
		t.Fatal("frame deadline")
	}
	c.gated = true
	if err := c.Advance(mcuFrameTicks - 1); err != nil || lines[0] {
		t.Fatalf("early frame line %v, err %v", lines, err)
	}
	if err := c.Advance(1); err != nil || !lines[0] || c.gated {
		t.Fatalf("frame failed to wake ARM, lines %v, err %v", lines, err)
	}
}
