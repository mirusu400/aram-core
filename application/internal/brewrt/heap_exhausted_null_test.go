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
