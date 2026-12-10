package ktf

import (
	"bytes"
	"context"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// MC_knlAlloc clears its block like MC_knlCalloc: on the handset they are one
// function. A title that frees a block and allocates again must not find its
// old bytes in the new one.
func TestKTFKernelAllocClearsARecycledBlock(t *testing.T) {
	runtime := newTestRuntime(t)
	table, err := runtime.buildKnlInterface()
	check(t, err)
	call := func(slot, argument uint32) uint32 {
		t.Helper()
		host, ok := runtime.hostCalls[readU32(t, runtime, table+slot*4)&^1]
		if !ok {
			t.Fatalf("kernel slot %d is not a host call", slot)
		}
		check(t, runtime.CPU.WriteRegister(cpu.RegisterR0, argument))
		value, err := host.handler(context.Background(), runtime)
		check(t, err)
		return value
	}
	const size = 256
	for _, slot := range []uint32{20, 21} {
		first := call(slot, size)
		data := runtime.wipicMemory[first].data
		check(t, runtime.CPU.WriteMemory(data, bytes.Repeat([]byte{0xa5}, size)))
		call(22, first)

		second := call(slot, size)
		if runtime.wipicMemory[second].data != data {
			t.Fatalf("slot %d: the freed block was not reused, so the test proves nothing", slot)
		}
		got := make([]byte, size)
		check(t, runtime.CPU.ReadMemory(data, got))
		if !bytes.Equal(got, make([]byte, size)) {
			t.Fatalf("slot %d: recycled block starts %x", slot, got[:16])
		}
		call(22, second)
	}
}
