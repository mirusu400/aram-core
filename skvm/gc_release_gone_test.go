package skvm

import "testing"

// A dead object whose service has already gone is still collected. The
// release error used to stop the sweep and fault the VM (issue #672).
func TestSKVMSweepFinishesWhenAServiceIsAlreadyGone(t *testing.T) {
	vm, err := New(map[string][]byte{"Game": syntheticClass(t)})
	check(t, err)
	clip, err := vm.services.Media.CreateClip(vm.serviceOwner, "audio/wav", 64)
	check(t, err)
	orphan := vm.NewObject("java/lang/Object", &audioClipState{clip: clip})
	socket := vm.NewObject("java/lang/Object", &socketConnectionState{socket: 0x7fff_0000_0001})
	other := vm.NewString("garbage")
	check(t, vm.services.Media.DestroyClip(vm.serviceOwner, clip, vm.services.Events))

	if err := vm.collectGarbage(); err != nil {
		t.Fatalf("collection failed over a service that was already gone: %v", err)
	}
	for _, reference := range []uint32{orphan, socket, other} {
		if _, live := vm.Object(reference); live {
			t.Fatalf("object %d survived the sweep", reference)
		}
	}
}
