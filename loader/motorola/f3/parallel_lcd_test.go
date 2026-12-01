package f3

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/loader/motorola/internal/romprobe"
	"github.com/mirusu400/aram-core/system"
)

func TestParallelLCDTX(t *testing.T) {
	var p parallelLCD
	p.Reset()
	read := func(off uint32, want uint32) {
		t.Helper()
		got, err := p.Read(off, system.Width16)
		if err != nil || got != want {
			t.Fatalf("offset %#x: got %#x, want %#x, %v", off, got, want, err)
		}
	}
	write := func(off, value uint32) {
		t.Helper()
		if err := p.Write(off, system.Width16, value); err != nil {
			t.Fatal(err)
		}
	}
	read(0, 0x3801)
	read(2, 0xfff1)
	read(4, 0xfff9)
	write(2, 0)
	read(2, 0xffc0)
	write(6, 0x1234)
	p.advance(100)
	read(4, 0xfff8)
	write(0, 0x3803)
	p.advance(32)
	if p.dataPins != 0x12 || !p.secondByte {
		t.Fatal("first TX byte not on pins")
	}
	p.advance(32)
	read(4, 0xfff9)
	if p.dataPins != 0x34 {
		t.Fatal("second TX byte not on pins")
	}
	write(0, 0x3c0f)
	write(6, 0x4567)
	p.advance(4)
	if p.dataPins != 0x67 {
		t.Fatal("low byte first")
	}
	p.advance(4)
	if p.dataPins != 0x45 {
		t.Fatal("high byte last")
	}
	write(6, 0xaa)
	write(0, 0)
	read(0, 0x3801)
	read(4, 0xfff9)
	if _, err := p.Read(8, system.Width16); err == nil {
		t.Fatal("invented external read data")
	}
}

func TestParallelLCDFullFIFOStallsARM(t *testing.T) {
	bus := system.NewBus()
	clock := &locoClock{}
	clock.Reset()
	p := &clock.lcd
	p.Reset()
	if err := p.Write(0, system.Width16, 0x3803); err != nil {
		t.Fatal(err)
	}
	for i := range 128 {
		if err := p.Write(6, system.Width16, uint32(i)); err != nil {
			t.Fatal(err)
		}
	}
	data := make([]byte, 20)
	// LDR r0,[pc,#8]; MOV r1,#255; STRH r1,[r0]; B .
	for i, v := range []uint32{0xe59f0008, 0xe3a010ff, 0xe1c010b0, 0xeafffffe, 0x1006} {
		binary.LittleEndian.PutUint32(data[i*4:], v)
	}
	if err := bus.MapROM("code", 0, data); err != nil {
		t.Fatal(err)
	}
	if err := bus.MapMMIO("parallel-lcd", 0x1000, 10, p); err != nil {
		t.Fatal(err)
	}
	session, err := romprobe.NewSession(context.Background(), bus, 0, clock)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	for _, tc := range []struct {
		cycles, retired uint64
		pending         bool
	}{
		{8, 3, true}, {55, 0, true}, {5, 4, false},
	} {
		result, err := session.Run(context.Background(), tc.cycles)
		if err != nil || result.CPU.Err != nil || result.CPU.Reason != cpu.StopBudget || result.CPU.Instructions != tc.retired || result.Elapsed != tc.cycles || p.pending != tc.pending {
			t.Fatalf("wait %+v: result %+v pending %t, err %v", tc, result, p.pending, err)
		}
	}
	if p.count != 128 || p.fifo[0] != 0xff || p.head != 1 {
		t.Fatal("stalled CPU word did not enter the first freed slot")
	}
}
