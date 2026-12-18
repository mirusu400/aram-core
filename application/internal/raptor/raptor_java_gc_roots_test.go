package raptor

import (
	"encoding/binary"
	"testing"

	wipirt "github.com/mirusu400/aram-core/application/internal/wipi"
)

func newJavaTestRuntime(t *testing.T) (*Runtime, *JavaRuntime, *wipirt.Runtime) {
	t.Helper()
	public := newPublicRuntime(t)
	runtime := &Runtime{
		CPU:             public.CPU,
		Public:          public,
		resolvedImports: make(map[raptorImportKey]uint64),
		importSlotByKey: make(map[raptorImportKey]uint32),
	}
	java, err := runtime.ensureJavaRuntime()
	check(t, err)
	return runtime, java, public
}

// drainHeapTo leaves the public heap with one free block of the given size
// and returns the unreferenced block that took the rest.
func drainHeapTo(t *testing.T, public *wipirt.Runtime, remaining uint32) uint32 {
	t.Helper()
	root := public.Heap.Root()
	if len(root.Free) != 1 {
		t.Fatalf("heap free list = %#v, want exactly one block for this test", root.Free)
	}
	free := root.Free[0].Size
	if free <= remaining {
		t.Fatalf("heap has %d bytes free, cannot leave %d", free, remaining)
	}
	garbage, err := public.Heap.Allocate(free-remaining, true)
	if err != nil || garbage == 0 {
		t.Fatalf("allocate garbage = 0x%08x, %v", garbage, err)
	}
	return garbage
}

// multianewarray builds the outer array first and the inner arrays after it.
// Nothing but the builder names the outer array until it returns, so an inner
// allocation that collects must not take it (issue #693).
func TestRaptorJavaMultiArrayKeepsTheOuterArrayWhileBuildingInnerOnes(t *testing.T) {
	runtime, _, public := newJavaTestRuntime(t)
	// Build one first so that class and vtable setup is not part of what the
	// measured build allocates.
	_, err := runtime.buildRaptorJavaMultiArray('I', []uint32{1, 1})
	check(t, err)

	// Room for the outer array and an inner header, but not for an inner body:
	// the first inner body has to collect.
	const innerLength = 8192
	drainHeapTo(t, public, 4096)
	array, err := runtime.buildRaptorJavaMultiArray('I', []uint32{2, innerLength})
	check(t, err)

	root := public.Heap.Root()
	if root.Allocations[array] == 0 {
		t.Fatalf("outer array 0x%08x was collected while its inner arrays were built", array)
	}
	body, err := public.ReadU32(array + 8)
	check(t, err)
	if root.Allocations[body] == 0 {
		t.Fatalf("outer array body 0x%08x was collected", body)
	}
	if count, err := public.ReadU32(body); err != nil || count != 2 {
		t.Fatalf("outer array length = %d, %v; want 2", count, err)
	}
	for index := uint32(0); index < 2; index++ {
		inner, err := public.ReadU32(body + 4 + index*4)
		check(t, err)
		if inner == 0 || root.Allocations[inner] == 0 {
			t.Fatalf("inner array %d = 0x%08x is not a live block", index, inner)
		}
		innerBody, err := public.ReadU32(inner + 8)
		check(t, err)
		if count, err := public.ReadU32(innerBody); err != nil || count != innerLength {
			t.Fatalf("inner array %d length = %d, %v; want %d", index, count, err, innerLength)
		}
	}
}

// A queued callback can be the only thing that names an object: the Runnable
// given to callSerially is in the queued call's arguments, and a preempted
// callback keeps its locals in its saved registers (issue #693).
func TestRaptorCallbackTasksAreGCRoots(t *testing.T) {
	runtime, java, public := newJavaTestRuntime(t)
	// The heap's first block is always found by the conservative scan.
	_, err := public.Heap.Allocate(16, true)
	check(t, err)
	queued, err := public.Heap.Allocate(16, true)
	check(t, err)
	parked, err := public.Heap.Allocate(16, true)
	check(t, err)
	dropped, err := public.Heap.Allocate(16, true)
	check(t, err)

	context := make([]byte, 64)
	binary.LittleEndian.PutUint32(context[20:], parked)
	runtime.CallbackTasks = []*CallbackTask{
		{Callback: wipirt.GuestCallback{Procedure: 0x1000, Args: [4]uint32{queued}}},
		nil,
		{Context: context},
	}
	java.Host.CollectJavaHeapForTest()

	root := public.Heap.Root()
	if root.Allocations[queued] == 0 {
		t.Error("the argument of a queued callback was collected")
	}
	if root.Allocations[parked] == 0 {
		t.Error("an object held in a preempted callback's saved registers was collected")
	}
	if root.Allocations[dropped] != 0 {
		t.Error("an unreferenced block survived, so the collection proves nothing")
	}
}

// The wrapper around an object a host method returns is two heap blocks. On a
// full heap that still holds garbage they must collect and retry like any
// other allocation, and the collection must take neither the returned object
// nor the half-built wrapper (issue #692).
func TestRaptorJavaHostWrapperCollectsWhenTheHeapIsFull(t *testing.T) {
	runtime, java, public := newJavaTestRuntime(t)
	// Wrap one String first so that class setup is not part of the measured
	// allocation.
	_, err := runtime.NewRaptorJavaString("warm-up")
	check(t, err)
	mirror, err := java.Host.NewJavaString("returned")
	check(t, err)
	drainHeapTo(t, public, 0)

	instance, err := runtime.wrapRaptorJavaObject(java, mirror)
	if err != nil {
		t.Fatalf("wrap a returned object on a full heap of garbage: %v", err)
	}
	root := public.Heap.Root()
	if root.Allocations[mirror] == 0 {
		t.Fatal("the returned object was collected while it was being wrapped")
	}
	if root.Allocations[instance] == 0 {
		t.Fatal("the wrapper header was collected before its body was linked")
	}
	fields, err := public.ReadU32(instance + 8)
	check(t, err)
	if fields == 0 || fields == instance || root.Allocations[fields] == 0 {
		t.Fatalf("wrapper body = 0x%08x for header 0x%08x, want a separate live block", fields, instance)
	}
	if java.ktfToLGT[mirror] != instance || java.lgtToKTF[instance] != mirror {
		t.Fatal("the wrapper is not recorded against the object it wraps")
	}
}
