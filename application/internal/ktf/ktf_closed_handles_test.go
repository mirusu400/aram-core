package ktf

import (
	"context"
	"errors"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// A completion queued for a clip must die with the clip: its handle address is
// reused, and the next clip there would receive an event it never caused
// (issue #670).
func TestKTFWIPICMediaDestroyDropsItsPendingCallbacks(t *testing.T) {
	r := newTestRuntime(t)
	handle, err := r.AllocateWords(24)
	check(t, err)
	other, err := r.AllocateWords(24)
	check(t, err)
	serviceID, err := r.Services.Media.CreateClip(r.ServiceOwner, "audio/x-smaf", 4096)
	check(t, err)
	r.wipicMediaClips[handle] = &ktfWIPICMediaClip{mediaType: "audio/x-smaf", capacity: 4096, volume: 100}
	r.wipicMediaServices[handle] = serviceID
	r.pendingMediaCallbacks = []ktfPendingMediaCallback{
		{handle: handle, event: 1}, {handle: other, event: 2}, {handle: handle, event: 3},
	}
	setKTFWIPICCallArguments(t, r, []uint32{handle})
	result, err := ktfWIPICMediaDestroy(context.Background(), r)
	check(t, err)
	if result != 0 {
		t.Fatalf("destroy = %08x", result)
	}
	if len(r.pendingMediaCallbacks) != 1 || r.pendingMediaCallbacks[0].handle != other {
		t.Fatalf("pending callbacks after destroy = %+v", r.pendingMediaCallbacks)
	}
}

// A DataBase used after closeDataBase throws what the title can catch.
func TestKTFClosedDataBaseThrowsDataBaseException(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	instance := newHostObject(t, r, "org/kwis/msp/db/DataBase")
	check(t, r.CPU.WriteRegister(cpu.RegisterR1, instance))
	_, err := r.handleDataBaseMethod(context.Background(), "getNumberOfRecords", "()I")
	var exception *ktfUnhandledJavaException
	if !errors.As(err, &exception) || exception.name != "org/kwis/msp/db/DataBaseException" {
		t.Fatalf("closed DataBase error = %v", err)
	}
}

// Freeing a clip handle with MC_knlFree releases the clip with it.
func TestKTFKernelFreeOfClipHandleReleasesTheClip(t *testing.T) {
	r := newTestRuntime(t)
	for round := 0; round < 600; round++ {
		handle, err := r.AllocateWords(24)
		check(t, err)
		serviceID, err := r.Services.Media.CreateClip(r.ServiceOwner, "audio/x-smaf", 4096)
		if err != nil {
			t.Fatalf("clip %d: %v", round, err)
		}
		r.wipicMediaClips[handle] = &ktfWIPICMediaClip{mediaType: "audio/x-smaf", capacity: 4096, volume: 100}
		r.wipicMediaServices[handle] = serviceID
		setKTFWIPICCallArguments(t, r, []uint32{handle})
		if _, err := ktfKernelFree(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.wipicMediaClips) != 0 || len(r.wipicMediaServices) != 0 {
		t.Fatal("freed clip handles kept their clips")
	}
}
