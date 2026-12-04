package guest

import (
	"math/rand"
	"reflect"
	"sort"
	"testing"
)

// referenceRelease is the original Release: append, sort the whole list, merge.
func referenceRelease(free []Block, address, size uint32) []Block {
	free = append(append([]Block(nil), free...), Block{Address: address, Size: size})
	sort.Slice(free, func(i, j int) bool { return free[i].Address < free[j].Address })
	merged := free[:0]
	for _, block := range free {
		if len(merged) != 0 {
			last := &merged[len(merged)-1]
			if last.Address+last.Size == block.Address {
				last.Size += block.Size
				continue
			}
		}
		merged = append(merged, block)
	}
	return merged
}

// Release places a block by binary search and merges it with its neighbours.
// It must leave exactly the free list the sort-everything version left, since
// first-fit allocation order, and so every later guest address, depends on it.
func TestHeapReleaseMatchesFullSortAndMerge(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	heap := NewHeap(nil, 0x1000, 1<<20)
	var live []uint32
	for step := 0; step < 20000; step++ {
		if len(live) == 0 || random.Intn(3) != 0 {
			address, err := heap.Allocate(uint32(1+random.Intn(512)), false)
			if err != nil {
				t.Fatal(err)
			}
			if address != 0 {
				live = append(live, address)
				continue
			}
		}
		if len(live) == 0 {
			continue
		}
		pick := random.Intn(len(live))
		address := live[pick]
		live[pick] = live[len(live)-1]
		live = live[:len(live)-1]
		want := referenceRelease(heap.Free, address, heap.Allocations[address])
		if !heap.Release(address) {
			t.Fatalf("step %d: release of a live block failed", step)
		}
		if !reflect.DeepEqual(heap.Free, want) {
			t.Fatalf("step %d: free list diverged from the reference", step)
		}
	}
	if heap.Release(0xdeadbee8) {
		t.Fatal("released an address that was never allocated")
	}
	for _, address := range live {
		heap.Release(address)
	}
	if want := []Block{{Address: 0x1000, Size: 1 << 20}}; !reflect.DeepEqual(heap.Free, want) {
		t.Fatalf("free list after releasing everything = %v", heap.Free)
	}
}
