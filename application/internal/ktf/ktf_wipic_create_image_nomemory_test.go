package ktf

import (
	"context"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// Creating an image on a heap with no room left answers "no memory" and
// leaves nothing half-built behind. It used to end the session with a host
// error (issue #670).
func TestKTFWIPICCreateImageOnAFullHeapAnswersNoMemory(t *testing.T) {
	encoded := ktfAnimatedTestGIF(t)
	runtime := newScratchKTFRuntime(t)
	memoryID, err := runtime.allocateWIPICMemory(uint32(len(encoded)), false)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(runtime.wipicMemory[memoryID].data, encoded))
	output := allocWords(t, runtime, 1)
	setKTFWIPICCallArguments(t, runtime, []uint32{output, memoryID, 0, uint32(len(encoded))})
	framebuffers, images := len(runtime.wipicFramebuffers), len(runtime.wipicImages)
	assets := len(runtime.Services.Assets.Snapshot().Assets)

	heap := runtime.Heap.Root()
	free := heap.Free
	heap.Free = nil
	result, err := ktfWIPICGraphicsCreateImage(context.Background(), runtime)
	heap.Free = free

	if err != nil {
		t.Fatalf("a full heap ended the call with a host error: %v", err)
	}
	if result != guest.WIPIReturnCode(guest.WIPINoMemory) {
		t.Fatalf("result = %#x, want the no-memory code", result)
	}
	if len(runtime.wipicFramebuffers) != framebuffers || len(runtime.wipicImages) != images {
		t.Fatal("the failed create left a framebuffer or image registered")
	}
	if got := len(runtime.Services.Assets.Snapshot().Assets); got != assets {
		t.Fatalf("the failed create left %d decoded assets, want %d", got, assets)
	}
}
