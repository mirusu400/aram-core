package skvm

import "testing"

// A MIDlet that never calls System.gc must still shed its temporaries, without
// losing what only a static, or only the host, still names (issue #662).
func TestCollectIfGrownReclaimsUnreferencedObjects(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	vm.classes["Holder"] = &runtimeClass{
		class:  &Class{Name: "Holder", SuperName: "java/lang/Object"},
		static: map[string]Value{},
	}
	kept := vm.NewString("kept")
	vm.classes["Holder"].static["kept"] = ReferenceValue(kept)
	application := vm.NewObject("Holder", nil)
	vm.SetApplicationReference(application)
	baseline := len(vm.heap)

	for index := 0; index < autoCollectMinimumObjects/2; index++ {
		vm.NewString("temporary")
	}
	check(t, vm.CollectIfGrown())
	if len(vm.heap) != baseline+autoCollectMinimumObjects/2 {
		t.Fatalf("collected a heap of %d objects, below the threshold", len(vm.heap))
	}
	for index := 0; index < autoCollectMinimumObjects; index++ {
		vm.NewString("temporary")
	}
	check(t, vm.CollectIfGrown())
	if len(vm.heap) > baseline {
		t.Fatalf("heap holds %d objects after collection, want at most %d", len(vm.heap), baseline)
	}
	for _, reference := range []uint32{kept, application} {
		if _, ok := vm.Object(reference); !ok {
			t.Fatalf("live object %d was collected", reference)
		}
	}
}

// A handful of large arrays is one object each but megabytes of host memory.
// Counting objects alone let them pile up until 65,536 objects had gone by
// (issue #681).
func TestCollectIfGrownReclaimsLargeArraysBeforeTheObjectThreshold(t *testing.T) {
	vm, err := New(map[string][]byte{})
	check(t, err)
	vm.classes["Holder"] = &runtimeClass{
		class:  &Class{Name: "Holder", SuperName: "java/lang/Object"},
		static: map[string]Value{},
	}
	const elements = 64 << 10
	kept := vm.newArray("[I", make([]Value, elements))
	vm.classes["Holder"].static["kept"] = ReferenceValue(kept)
	baseline := len(vm.heap)

	// Below the element budget nothing is collected.
	dropped := autoCollectArrayElements/elements - 2
	for index := 0; index < dropped; index++ {
		vm.newArray("[I", make([]Value, elements))
	}
	check(t, vm.CollectIfGrown())
	if len(vm.heap) != baseline+dropped {
		t.Fatalf("collected at %d array elements, below the budget", vm.arrayElementsSinceCollect)
	}

	// Past it the arrays go, long before the heap holds 65,536 objects.
	for index := 0; index < 4; index++ {
		vm.newArray("[I", make([]Value, elements))
	}
	if len(vm.heap) >= autoCollectMinimumObjects {
		t.Fatalf("test heap of %d objects reaches the object threshold", len(vm.heap))
	}
	check(t, vm.CollectIfGrown())
	if len(vm.heap) != baseline {
		t.Fatalf("heap holds %d objects after collection, want %d", len(vm.heap), baseline)
	}
	if _, ok := vm.Object(kept); !ok {
		t.Fatal("live array was collected")
	}
	if vm.arrayElementsSinceCollect != 0 || vm.arrayCollectAt != elements {
		t.Fatalf("after collection: %d elements counted, next at %d; want 0 and %d",
			vm.arrayElementsSinceCollect, vm.arrayCollectAt, elements)
	}
}
