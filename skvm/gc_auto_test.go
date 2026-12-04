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
