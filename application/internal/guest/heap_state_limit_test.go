package guest

import (
	"bytes"
	"testing"
)

// A heap with more allocations than a load accepts must not save: the save
// would succeed and could never be loaded (issue #670).
func TestWriteHeapAllocationsRefusesWhatALoadWouldRefuse(t *testing.T) {
	allocations := make(map[uint32]uint32, MaxSavedHeapAllocations+1)
	for index := uint32(0); index <= MaxSavedHeapAllocations; index++ {
		allocations[0x10000000+index*8] = 8
	}
	var buffer bytes.Buffer
	writer := NewStateWriter(&buffer)
	WriteHeapAllocations(writer, allocations)
	if writer.Err == nil {
		t.Fatal("a heap with more allocations than a load accepts was saved")
	}
	delete(allocations, 0x10000000)
	buffer.Reset()
	writer = NewStateWriter(&buffer)
	WriteHeapAllocations(writer, allocations)
	if writer.Err != nil {
		t.Fatalf("a heap at the limit did not save: %v", writer.Err)
	}
}
