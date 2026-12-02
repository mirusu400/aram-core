package wipi

import (
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

func TestBrokenDownTimeReusesStaticStorage(t *testing.T) {
	r := newPublicRuntime(t)
	input, err := r.Heap.Allocate(8, true)
	check(t, err)
	blocks := len(r.Heap.Allocations)
	var first uint32
	for i := range 64 {
		check(t, r.writeU64(input, uint64(i)))
		check(t, r.CPU.WriteRegister(cpu.RegisterR0, input))
		name := "localtime"
		if i%2 != 0 {
			name = "gmtime"
		}
		result, handled, err := r.dispatchCStdlib(name)
		check(t, err)
		if !handled || result.Low == 0 {
			t.Fatalf("%s returned no struct tm", name)
		}
		if i == 0 {
			first = result.Low
		}
		seconds, err := r.ReadU32(first)
		check(t, err)
		if result.Low != first || seconds != uint32(i%60) || len(r.Heap.Allocations) != blocks {
			t.Fatalf("%s call %d: pointer %#x, seconds %d, heap blocks %d", name, i, result.Low, seconds, len(r.Heap.Allocations))
		}
	}
}
