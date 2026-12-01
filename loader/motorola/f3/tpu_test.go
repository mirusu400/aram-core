package f3

import (
	"encoding/binary"
	"strings"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

func TestTimingPagesAndDRPDispatch(t *testing.T) {
	bus := system.NewBus()
	d := &drpLoader{words: make(map[uint32]uint16)}
	if err := mapDRPLoader(bus, d); err != nil {
		t.Fatal(err)
	}
	tpu, err := mapTimingUnit(bus)
	if err != nil {
		t.Fatal(err)
	}
	b := boardBus{bus, tpu, d}
	write := func(addr uint32, value uint16) {
		t.Helper()
		var word [2]byte
		binary.LittleEndian.PutUint16(word[:], value)
		if err := b.Write(addr, word[:], cpu.PermissionWrite); err != nil {
			t.Fatal(err)
		}
	}
	move := func(reg, val uint16) uint16 { return 0x8000 | val<<5 | reg }
	write(0xffff0508, 0x2080)
	write(0xffff2080, 0x5566)
	write(0xffff2082, 0x1122)
	write(0xffff9000, 0) // First page sleeps immediately.
	write(tpuControlBase, 0x404)
	if tpu.page != 1 || tpu.ctrl&4 != 0 {
		t.Fatalf("SLEEP control %#x, page %d", tpu.ctrl, tpu.page)
	}
	program := []uint16{0x2064, 0x6000, move(4, 0x80), move(5, 0x30), move(10, 0), move(11, 5), move(1, 1), 0}
	for i, op := range program {
		write(0xffff9000+uint32(i)*2, op)
	}
	write(tpuControlBase, 0x404)
	if tpu.page != 0 || tpu.ctrl&4 != 0 || tpu.qbit != 107 || d.regOnPC != 0x2080 || d.regOnIR != 0x11225566 {
		t.Fatalf("TPU control %#x page %d qbit %d, REG_ON PC %#x IR %#x", tpu.ctrl, tpu.page, tpu.qbit, d.regOnPC, d.regOnIR)
	}
	var word [2]byte
	for _, addr := range []uint32{0xffff0504, 0xffff2080, 0xffff4000} {
		if err := b.Read(addr, word[:], cpu.PermissionRead); err == nil || !strings.Contains(err.Error(), "pending DRP2 REG_ON") {
			t.Fatalf("pending RF data at %#x: %v", addr, err)
		}
	}
}
