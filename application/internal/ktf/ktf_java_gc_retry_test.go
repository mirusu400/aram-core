package ktf

import (
	"errors"
	"testing"
)

// A title that drops and rebuilds large arrays fills the heap again long
// before it has made ktfGCGrowthBeforeRetry new blocks. Every such refill must
// collect; refusing left reclaimable memory in place and ended the title
// (issue #659).
func TestKTFJavaHeapCollectsAgainAfterLargeGarbage(t *testing.T) {
	r := newTestRuntime(t)
	const blockBytes = 1 << 20
	total := uint64(0)
	for _, block := range r.Heap.Root().Free {
		total += uint64(block.Size)
	}
	// Enough unreferenced megabyte blocks to fill the heap four times over.
	rounds := int(total/blockBytes)*4 + 4
	for index := 0; index < rounds; index++ {
		address, err := r.allocateJavaHeapBytes(blockBytes, false)
		check(t, err)
		if address == 0 {
			t.Fatalf("allocation %d of %d failed with %d live blocks", index, rounds, len(r.Heap.Root().Allocations))
		}
	}
}

// A live set that really fills the heap must not pay for a collection on every
// small failed request, yet a large one is still worth a look.
func TestKTFJavaHeapThrottlesFutileCollections(t *testing.T) {
	r := newTestRuntime(t)
	collections := 0
	r.AddGCRootWalker(func(mark func(uint32)) {
		collections++
		for address := range r.Heap.Root().Allocations {
			mark(address)
		}
	})
	for _, size := range []uint32{1 << 20, 4096} {
		for {
			address, err := r.allocateJavaHeapBytes(size, false)
			check(t, err)
			if address == 0 {
				break
			}
		}
	}
	r.collectJavaHeap()
	r.javaHeapCollected = len(r.Heap.Root().Allocations)
	settled := collections
	for index := 0; index < ktfGCBytesBeforeRetry/4096/2; index++ {
		address, err := r.allocateJavaHeapBytes(4096, false)
		check(t, err)
		if address != 0 {
			t.Fatal("allocation succeeded on a full heap")
		}
	}
	if collections != settled {
		t.Fatalf("small failed requests ran %d collections", collections-settled)
	}
	address, err := r.allocateJavaHeapBytes(ktfGCBytesBeforeRetry, false)
	check(t, err)
	if address != 0 {
		t.Fatal("allocation succeeded on a full heap")
	}
	if collections != settled+1 {
		t.Fatalf("large failed request ran %d collections, want 1", collections-settled)
	}
}

// When the live set really fills the heap, a Java array the title asks for is
// refused with OutOfMemoryError, not with a Go error that ends the session
// (issue #659).
func TestKTFJavaArrayOnFullHeapThrowsOutOfMemoryError(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	r.AddGCRootWalker(func(mark func(uint32)) {
		for address := range r.Heap.Root().Allocations {
			mark(address)
		}
	})
	// Leave room for the exception object, but not for a megabyte array.
	for {
		address, err := r.allocateJavaHeapBytes(1<<20, false)
		check(t, err)
		if address == 0 {
			break
		}
	}
	_, err := r.newJavaByteArray(make([]byte, 2<<20))
	var exception *ktfUnhandledJavaException
	if !errors.As(err, &exception) || exception.name != "java/lang/OutOfMemoryError" {
		t.Fatalf("array on a full heap: %v", err)
	}
	if r.raisingOutOfMemory {
		t.Fatal("out-of-memory guard was left set")
	}
}
