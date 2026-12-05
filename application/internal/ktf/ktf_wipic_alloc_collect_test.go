package ktf

import "testing"

// MC_knlAlloc and the off-screen framebuffer must collect Java garbage before
// reporting that the heap is full (issue #670).
func TestKTFWIPICAllocationsCollectJavaGarbage(t *testing.T) {
	r := newTestRuntime(t)
	// Fill the heap with unreferenced megabyte blocks.
	for {
		address, err := r.Heap.Allocate(1<<20, false)
		check(t, err)
		if address == 0 {
			break
		}
	}
	memoryID, err := r.allocateWIPICMemory(2<<20, false)
	check(t, err)
	if memoryID == 0 {
		t.Fatal("kernel allocation failed with a heap full of garbage")
	}
	for {
		address, err := r.Heap.Allocate(1<<20, false)
		check(t, err)
		if address == 0 {
			break
		}
	}
	r.javaHeapRequestedSinceGC = ktfGCBytesBeforeRetry
	framebuffer, err := r.createWIPICFramebuffer(240, 320, false)
	check(t, err)
	if framebuffer == 0 {
		t.Fatal("framebuffer allocation failed with a heap full of garbage")
	}
	// The earlier kernel block survived the second collection.
	if _, live := r.Heap.Root().Allocations[r.wipicMemory[memoryID].base]; !live {
		t.Fatal("a live kernel allocation was collected")
	}
}
