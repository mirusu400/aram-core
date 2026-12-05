package wipi

import "testing"

// Handles are refused at the number a state can hold, so a title that leaks
// them cannot run itself into a state that will not save (issue #671).
func TestWIPIHandleTablesStopAtWhatAStateHolds(t *testing.T) {
	runtime := newPublicRuntime(t)
	name, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(name, []byte("scores"), -1); err != nil {
		t.Fatal(err)
	}
	opened := 0
	for attempt := 0; attempt < MaxSavedEntries+8; attempt++ {
		if handle := int32(dispatchPublicAPI(t, runtime, "MC_dbOpenDataBase", name, 8, 1, 0).Low); handle > 0 {
			opened++
		}
	}
	if opened != MaxSavedEntries || len(runtime.DatabaseHandles) != MaxSavedEntries {
		t.Fatalf("opened %d database handles, table holds %d", opened, len(runtime.DatabaseHandles))
	}

	before := len(runtime.Framebuffers)
	for len(runtime.Framebuffers) < MaxSavedFramebuffers {
		handle, err := runtime.newFramebuffer(1, 1, true)
		check(t, err)
		if handle == 0 {
			t.Fatalf("framebuffer %d refused below the limit", len(runtime.Framebuffers)-before)
		}
	}
	if handle, err := runtime.newFramebuffer(1, 1, true); err != nil || handle != 0 {
		t.Fatalf("framebuffer past the limit = %#x, %v", handle, err)
	}
}
