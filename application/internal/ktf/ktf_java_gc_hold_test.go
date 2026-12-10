package ktf

import "testing"

// newHoldTestRuntime leaves the heap's first block allocated: its address is
// the heap base, which a conservative scan finds elsewhere in guest memory.
func newHoldTestRuntime(t *testing.T) *Runtime {
	t.Helper()
	r := newTestRuntime(t)
	allocWords(t, r, 2)
	return r
}

func ktfBlockLive(r *Runtime, address uint32) bool {
	_, live := r.Heap.Root().Allocations[address]
	return live
}

// A builder makes several blocks and links them at the end. Until then nothing
// refers to the first ones, so a collection started by a later allocation must
// not take them (issue #670).
func TestKTFConstructionHoldKeepsUnlinkedBlocks(t *testing.T) {
	r := newHoldTestRuntime(t)
	release := r.holdJavaConstruction()
	name, err := r.allocateBytes([]byte("name"), true)
	check(t, err)
	inner := r.holdJavaConstruction()
	record, err := r.AllocateWords(7)
	check(t, err)
	inner()
	r.collectJavaHeap()
	if !ktfBlockLive(r, name) || !ktfBlockLive(r, record) {
		t.Fatalf("held blocks collected: name=%t record=%t", ktfBlockLive(r, name), ktfBlockLive(r, record))
	}
	release()
	r.collectJavaHeap()
	if ktfBlockLive(r, name) || ktfBlockLive(r, record) {
		t.Fatal("blocks stayed held after the outermost hold ended")
	}
}

// A host handler's blocks stay until it returns, but a host call made while it
// has called back into the guest releases its own: guest allocation under a
// long-running handler must stay collectable.
func TestKTFHostCallHoldReleasesOnlyItsOwnBlocks(t *testing.T) {
	r := newHoldTestRuntime(t)
	outer := r.holdJavaHostCall()
	first, err := r.AllocateWords(2)
	check(t, err)

	nested := r.holdJavaHostCall()
	second, err := r.AllocateWords(2)
	check(t, err)
	// An object constructor's own pin must not drop what the handler holds.
	unpin := r.pinJavaConstruction(second)
	third, err := r.AllocateWords(2)
	check(t, err)
	unpin()
	r.collectJavaHeap()
	if !ktfBlockLive(r, first) || !ktfBlockLive(r, second) || !ktfBlockLive(r, third) {
		t.Fatal("a block was collected while its handler was running")
	}
	nested()

	r.collectJavaHeap()
	if ktfBlockLive(r, second) || ktfBlockLive(r, third) {
		t.Fatal("a finished host call still holds its blocks")
	}
	if !ktfBlockLive(r, first) {
		t.Fatal("the running handler lost its block when a nested call returned")
	}
	outer()
	r.collectJavaHeap()
	if ktfBlockLive(r, first) {
		t.Fatal("block stayed held after its handler returned")
	}
	if len(r.javaConstructionRoots) != 0 || r.javaConstructionHolds != 0 {
		t.Fatalf("holds left behind: %d roots, depth %d", len(r.javaConstructionRoots), r.javaConstructionHolds)
	}
}
