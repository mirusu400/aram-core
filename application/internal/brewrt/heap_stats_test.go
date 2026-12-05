package brewrt

import "testing"

// Freed memory is available memory. CheckAvail and GetMemStats looked only at
// the heap's high-water mark, which never comes down (issue #674).
func TestHeapStatsCountFreedBlocks(t *testing.T) {
	r := newSyntheticRuntime(t)
	before := r.heapInUse()
	remaining := heapBase + heapSize - r.heapNext
	block, err := r.allocateGuest(remaining - 64)
	check(t, err)
	if r.heapCanFit(1 << 20) {
		t.Fatal("a megabyte fits a heap with 64 bytes left")
	}
	r.releaseGuest(block)
	if !r.heapCanFit(1 << 20) {
		t.Fatal("no room reported after the block holding nearly the whole heap was freed")
	}
	if got := r.heapInUse(); got != before {
		t.Fatalf("in use after alloc and free = %d, want %d", got, before)
	}
	if r.heapCanFit(heapSize + 1) {
		t.Fatal("a request larger than the heap was reported to fit")
	}
}
