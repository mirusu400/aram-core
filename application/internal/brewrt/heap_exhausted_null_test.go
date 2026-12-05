package brewrt

import (
	"errors"
	"image"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// A full applet heap is answered with NULL, which a title tests for, not
// with a host error that ends the session (issue #674).
func TestFullHeapAnswersNULLInsteadOfAHostError(t *testing.T) {
	r := newSyntheticRuntime(t)
	r.heapNext, r.heapFree = heapBase+heapSize, nil

	if _, err := r.createNativeBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8))); !errors.Is(err, errBREWHeapExhausted) {
		t.Fatalf("bitmap on a full heap: %v, want the heap-exhausted error", err)
	}
	r.textControl.textPtr = 0
	check(t, r.cpu.WriteRegister(cpu.RegisterR0, 0xdeadbeef))
	if err := r.returnTextControlPointer(); err != nil {
		t.Fatalf("text pointer on a full heap ended with a host error: %v", err)
	}
	if pointer, err := r.cpu.ReadRegister(cpu.RegisterR0); err != nil || pointer != 0 {
		t.Fatalf("text pointer on a full heap = %#x, %v; want NULL", pointer, err)
	}
}

// An image resource loaded on a full heap answers NULL too, and a load that
// fails after its bitmap was made gives the bitmap back.
func TestImageResourceOnAFullHeapAnswersNULL(t *testing.T) {
	resource := append([]byte{12, 0}, []byte("image/sis\x00")...)
	resource = append(resource, []byte("SAF\x00\x00\x00\x00\x00")...)
	load := func(t *testing.T, r *Runtime) uint32 {
		t.Helper()
		pathAt := heapBase + 0x100
		check(t, r.cpu.WriteMemory(pathAt, []byte("assets/game.bar\x00")))
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0: 0xdeadbeef,
			cpu.RegisterR1: pathAt,
			cpu.RegisterR2: 42,
			cpu.RegisterR3: brewViewerHandler,
			cpu.RegisterLR: returnTrap | 1,
		} {
			check(t, r.cpu.WriteRegister(register, value))
		}
		handled, _, _, err := r.handleAppletMethodTrap(shellMethodTrapBase + 19*2 + 2)
		if err != nil || !handled {
			t.Fatalf("LoadResObject on a short heap: handled=%v err=%v", handled, err)
		}
		object, err := r.cpu.ReadRegister(cpu.RegisterR0)
		check(t, err)
		return object
	}
	newRuntime := func(t *testing.T) *Runtime {
		r := newSyntheticRuntime(t)
		r.files = map[string][]byte{
			"assets/game.bar": buildResourceFile(brewImageResourceKind, 42, resource),
		}
		return r
	}

	full := newRuntime(t)
	full.heapNext, full.heapFree = heapBase+heapSize, nil
	if object := load(t, full); object != 0 {
		t.Fatalf("image resource on a full heap = %#x, want NULL", object)
	}

	// Room for the bitmap but not for the image object that wraps it.
	probe := newRuntime(t)
	before := probe.heapNext
	if object := load(t, probe); object == 0 {
		t.Fatal("image resource did not load on an empty heap")
	}
	bitmapBytes := probe.heapNext - before - 8
	short := newRuntime(t)
	short.heapNext, short.heapFree = heapBase+heapSize-bitmapBytes, nil
	if object := load(t, short); object != 0 {
		t.Fatalf("image resource with no room for its object = %#x, want NULL", object)
	}
	if len(short.nativeImages) != 0 {
		t.Fatal("the failed load kept its bitmap")
	}
	free := heapBase + heapSize - short.heapNext
	for _, block := range short.heapFree {
		free += block.size
	}
	if free != bitmapBytes {
		t.Fatalf("the failed load gave back %d of %d bytes", free, bitmapBytes)
	}
}
