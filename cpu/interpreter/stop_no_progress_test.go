package interpreter

import (
	"testing"
	"time"

	"github.com/mirusu400/aram-core/cpu"
)

// With a system bus attached, a pending stop makes the interpreter decline to
// run an instruction. A tier that falls back to it for an untranslatable
// instruction must hand back to the run loop, not retry the same PC for ever
// (issue #675).
func TestTierReturnsWhenInterpreterDeclinesForAStop(t *testing.T) {
	bus := &testSystemBus{memory: make(map[uint32]byte)}
	backend := NewJIT()
	check(t, backend.AttachSystemBus(bus))
	const pc = 0x2000
	untranslatable := false
	for _, opcode := range []uint16{0xdf00, 0xbe00, 0xde00, 0xb660, 0xe800, 0xb100} {
		bus.memory[pc], bus.memory[pc+1] = byte(opcode), byte(opcode>>8)
		backend.jitGen++
		if backend.jitBlockAt(pc) == nil {
			untranslatable = true
			break
		}
	}
	if !untranslatable {
		t.Skip("no untranslatable Thumb opcode among the candidates")
	}
	backend.mode = cpu.ModeThumb
	backend.setModeFlag()
	backend.regs[cpu.RegisterPC] = pc
	backend.stopped.Store(true)
	done := make(chan uint64, 1)
	go func() {
		executed, _, _ := backend.runThumbJIT(1 << 20)
		done <- executed
	}()
	select {
	case executed := <-done:
		if executed != 0 {
			t.Fatalf("ran %d instructions with a stop pending", executed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tier kept retrying an instruction the interpreter declined")
	}
}
