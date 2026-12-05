package raptor

import (
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// The record that a mirror is a primitive array must go when the mirror is
// collected. Left behind, an unrelated object later allocated at the same
// address was treated as an array and had bytes copied over it (issue #671).
func TestRaptorPrimitiveArrayRecordDiesWithItsMirror(t *testing.T) {
	public := newPublicRuntime(t)
	runtime := &Runtime{
		CPU:             public.CPU,
		Public:          public,
		resolvedImports: make(map[raptorImportKey]uint64),
		importSlotByKey: make(map[raptorImportKey]uint32),
	}
	java, err := runtime.ensureJavaRuntime()
	check(t, err)
	mirror, err := java.Host.AllocateJavaHeapBytes(16, true)
	check(t, err)
	runtime.noteRaptorPrimitiveArray(java, mirror, 1)
	for register := cpu.RegisterR0; register <= cpu.RegisterR12; register++ {
		check(t, runtime.CPU.WriteRegister(register, 0))
	}
	java.Host.CollectJavaHeapForTest()
	if public.Heap.Root().Allocations[mirror] != 0 {
		t.Fatalf("unreferenced block 0x%08x survived collection", mirror)
	}
	if _, kept := java.primitiveArrays[mirror]; kept {
		t.Fatalf("collected mirror 0x%08x is still recorded as a primitive array", mirror)
	}
}
