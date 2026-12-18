package skvm

import (
	"math"
	"testing"
)

// The reference counter is 32 bits and only counts upwards. Once it has been
// round, the next number can belong to an object that is still alive, and
// allocating over it replaced that object under every field naming it
// (issue #683).
func TestNewObjectStepsOverLiveReferencesAfterTheCounterWraps(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	early := vm.NewString("early")
	following := vm.nextReference

	vm.nextReference = math.MaxUint32
	last := vm.NewString("last")
	if last != math.MaxUint32 {
		t.Fatalf("last reference = %#x, want %#x", last, uint32(math.MaxUint32))
	}
	live := make(map[uint32]bool, len(vm.heap))
	for reference := range vm.heap {
		live[reference] = true
	}

	seen := make(map[uint32]bool)
	for index := uint32(0); index < following+8; index++ {
		reference := vm.NewString("after")
		if reference == 0 {
			t.Fatal("allocation returned the null reference")
		}
		if live[reference] {
			t.Fatalf("allocation reused live reference %d", reference)
		}
		if seen[reference] {
			t.Fatalf("allocation returned reference %d twice", reference)
		}
		seen[reference] = true
	}
	for reference, want := range map[uint32]string{early: "early", last: "last"} {
		got, err := vm.String(reference)
		check(t, err)
		if got != want {
			t.Fatalf("object %d = %q, want %q", reference, got, want)
		}
	}
}

// A state saved after the counter went round holds objects at or past the
// counter. It must load, and the loaded VM must go on stepping over them.
func TestVMStateKeepsReferencesReusedAcrossRestore(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	vm.classes["Holder"] = &runtimeClass{
		class:  &Class{Name: "Holder", SuperName: "java/lang/Object"},
		static: map[string]Value{},
	}
	vm.nextReference = math.MaxUint32
	last := vm.NewString("last")
	vm.classes["Holder"].static["last"] = ReferenceValue(last)
	wrapped := vm.NewString("wrapped")
	vm.classes["Holder"].static["wrapped"] = ReferenceValue(wrapped)
	if !vm.referencesReused {
		t.Fatal("the counter wrapped without recording it")
	}

	saved, err := vm.MarshalBinary()
	check(t, err)
	check(t, vm.UnmarshalBinary(saved))
	if !vm.referencesReused {
		t.Fatal("restore forgot that references are being reused")
	}
	vm.nextReference = last
	if reference := vm.NewString("after"); reference == last || reference == 0 {
		t.Fatalf("allocation after restore returned reference %d", reference)
	}
	got, err := vm.String(last)
	check(t, err)
	if got != "last" {
		t.Fatalf("object %d = %q after restore, want %q", last, got, "last")
	}
}
