// Package guest holds the platform-neutral guest-memory and savestate
// primitives shared by every runtime adapter under application.
package guest

import (
	"sort"

	"github.com/mirusu400/aram-core/cpu"
)

type Heap struct {
	CPU           cpu.Backend
	Free          []Block
	Allocations   map[uint32]uint32
	CRequestSizes map[uint32]uint32 // Logical C allocation sizes, excluding guard and alignment bytes.
	Shared        *Heap
}

type Block struct {
	Address uint32
	Size    uint32
}

func NewHeap(backend cpu.Backend, base, size uint32) Heap {
	return Heap{
		CPU:         backend,
		Free:        []Block{{Address: base, Size: size}},
		Allocations: make(map[uint32]uint32),
	}
}

// Root returns the allocator that owns this heap's free list. Some runtimes
// share one guest address space, so copying a Heap would otherwise copy
// only the slice header and let their free lists diverge into overlapping
// allocations.
func (h *Heap) Root() *Heap {
	for h.Shared != nil {
		h = h.Shared
	}
	return h
}

// AllocateC serves a title's own malloc-style request (MC_knlAlloc,
// MC_knlCalloc and their realloc wrapper). It keeps at least one byte after
// the requested size that belongs to no other block.
//
// Allocate packs blocks flush against each other, but a handset's C heap does
// not: a block header or rounding slack separates two allocations. Titles
// depend on that without knowing it. A string builder that tests only for room
// for the next character appends it with sprintf(buf+len, "%c", c), so on an
// exactly full buffer the terminating NUL lands one byte past the end. Packed
// flush, that NUL zeroed the low byte of the next object's class-descriptor
// pointer, and the title's next virtual call on that object jumped into data
// (issue #577).
func (h *Heap) AllocateC(size uint32, clearMemory bool) (uint32, error) {
	if size == ^uint32(0) {
		return 0, nil
	}
	address, err := h.Allocate(size+1, clearMemory)
	if err == nil && address != 0 {
		h.SetCRequestSize(address, size)
	}
	return address, err
}

// SetCRequestSize also records in-place reallocs, whose physical block can be
// much larger than the new requested size.
func (h *Heap) SetCRequestSize(address, size uint32) {
	h = h.Root()
	if h.CRequestSizes == nil {
		h.CRequestSizes = make(map[uint32]uint32)
	}
	h.CRequestSizes[address] = size
}

func (h *Heap) Allocate(size uint32, clearMemory bool) (uint32, error) {
	h = h.Root()
	if size == 0 {
		size = 1
	}
	if size > ^uint32(0)-7 {
		return 0, nil
	}
	size = (size + 7) &^ 7
	for index, block := range h.Free {
		if block.Size < size {
			continue
		}
		address := block.Address
		h.Allocations[address] = size
		if block.Size == size {
			h.Free = append(h.Free[:index], h.Free[index+1:]...)
		} else {
			h.Free[index].Address += size
			h.Free[index].Size -= size
		}
		if clearMemory {
			if err := ZeroMemory(h.CPU, address, size); err != nil {
				return 0, err
			}
		}
		return address, nil
	}
	return 0, nil
}

// Release returns one block to the free list. The list is kept sorted by
// address with no two neighbours touching, so the block's place is found by
// binary search and it can only merge with the entries on either side.
// Sorting and re-merging the whole list here made every free cost in
// proportion to how fragmented the heap had become (issue #671).
func (h *Heap) Release(address uint32) bool {
	h = h.Root()
	size, ok := h.Allocations[address]
	if !ok {
		return false
	}
	delete(h.CRequestSizes, address)
	delete(h.Allocations, address)
	index := sort.Search(len(h.Free), func(i int) bool {
		return h.Free[i].Address >= address
	})
	joinsPrevious := index > 0 &&
		h.Free[index-1].Address+h.Free[index-1].Size == address
	joinsNext := index < len(h.Free) && address+size == h.Free[index].Address
	switch {
	case joinsPrevious && joinsNext:
		h.Free[index-1].Size += size + h.Free[index].Size
		h.Free = append(h.Free[:index], h.Free[index+1:]...)
	case joinsPrevious:
		h.Free[index-1].Size += size
	case joinsNext:
		h.Free[index].Address = address
		h.Free[index].Size += size
	default:
		h.Free = append(h.Free, Block{})
		copy(h.Free[index+1:], h.Free[index:])
		h.Free[index] = Block{Address: address, Size: size}
	}
	return true
}

// ReleaseAll frees many blocks at once and answers how many it freed. Release
// sorts and merges the whole free list per call, which a collector freeing a
// million blocks cannot afford: this pays that cost once.
func (h *Heap) ReleaseAll(addresses []uint32) int {
	h = h.Root()
	freed := 0
	for _, address := range addresses {
		size, ok := h.Allocations[address]
		if !ok {
			continue
		}
		delete(h.CRequestSizes, address)
		delete(h.Allocations, address)
		h.Free = append(h.Free, Block{Address: address, Size: size})
		freed++
	}
	if freed == 0 {
		return 0
	}
	sort.Slice(h.Free, func(i, j int) bool {
		return h.Free[i].Address < h.Free[j].Address
	})
	merged := h.Free[:0]
	for _, block := range h.Free {
		if len(merged) != 0 {
			last := &merged[len(merged)-1]
			if last.Address+last.Size == block.Address {
				last.Size += block.Size
				continue
			}
		}
		merged = append(merged, block)
	}
	h.Free = merged
	return freed
}
