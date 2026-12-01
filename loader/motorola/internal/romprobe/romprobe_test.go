package romprobe

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/system"
)

func armWords(words ...uint32) []byte {
	data := make([]byte, 4*len(words))
	for i, word := range words {
		binary.LittleEndian.PutUint32(data[4*i:], word)
	}
	return data
}

func TestRunSparseROM(t *testing.T) {
	// Load r0 from a separate segment at 16, then store it to address 0.
	code := armWords(0xe59f0008, 0xe5810000)
	original := bytes.Clone(code)
	image := []Segment{{0, code}, {16, armWords(0x1234aabb)}}
	result, err := Run(context.Background(), image, 0, 1)
	if err != nil || result.CPU.Reason != cpu.StopBudget || result.CPU.PC != 4 || result.Fault != nil {
		t.Fatalf("budget stop = %+v, %v", result, err)
	}
	result, err = Run(context.Background(), image, 0, 100)
	f := result.Fault
	if err != nil || result.CPU.Instructions != 1 || result.CPU.Reason != cpu.StopFault ||
		!errors.Is(result.CPU.Err, cpu.ErrPermissionDenied) || f == nil ||
		f.PC != 4 || f.Address != 0 || f.Permission != cpu.PermissionWrite || f.Width != 4 ||
		f.Value != 0x1234aabb || f.Mode != cpu.ModeARM || !bytes.Equal(code, original) {
		t.Fatalf("ROM write = %+v, %v", result, err)
	}
	result, err = Run(context.Background(), image, 8, 100)
	f = result.Fault
	if err != nil || result.CPU.Instructions != 0 || f == nil || f.PC != 8 || f.Address != 8 ||
		f.Width != 4 || f.Permission != cpu.PermissionExecute || !errors.Is(f, cpu.ErrInvalidAddress) {
		t.Fatalf("fetch in gap = %+v, %v", result, err)
	}
}

func TestRunRejectsOverlappingSegmentsAndExcessiveBudget(t *testing.T) {
	seg := Segment{Address: 0, Bytes: armWords(0xeafffffe)}
	if _, err := Run(context.Background(), []Segment{seg, seg}, 0, 10); err == nil {
		t.Fatal("accepted overlapping segments")
	}
	if _, err := Run(context.Background(), []Segment{seg}, 0, MaxInstructions+1); err == nil {
		t.Fatal("accepted excessive budget")
	}
}

func TestSessionResumesThumbAndRegisters(t *testing.T) {
	ctx := context.Background()
	bus := system.NewBus()
	// MOV r0,#9; BX r0; then in Thumb MOVS r1,#17; STR r1,[r2].
	if err := bus.MapROM("code", 0, armWords(0xe3a00009, 0xe12fff10, 0x60112111)); err != nil {
		t.Fatal(err)
	}
	s, err := NewSession(ctx, bus, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Run(ctx, MaxBoardInstructions+1); err == nil {
		t.Fatal("accepted excessive board budget")
	}
	for _, pc := range []uint32{4, 8, 10} {
		r, err := s.Run(ctx, 1)
		if err != nil || r.CPU.Err != nil || r.CPU.PC != pc || r.CPU.Instructions != 1 {
			t.Fatalf("at %#x: %+v %v", pc, r, err)
		}
	}
	r, err := s.Run(ctx, 1)
	if err != nil || r.Fault == nil || r.Fault.Mode != cpu.ModeThumb || r.Fault.Value != 17 || r.Fault.PC != 10 {
		t.Fatalf("Thumb store: %+v, %v", r, err)
	}
	if _, err = s.Run(ctx, 1); err == nil {
		t.Fatal("stepped past a rejected instruction")
	}
}
