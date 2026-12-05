package wipi

import "testing"

// Lengths and widths that come from the title must not turn into host
// allocations of the same size (issue #671).
func TestWIPIGuestLengthsDoNotSizeHostAllocations(t *testing.T) {
	runtime := newPublicRuntime(t)
	buffer, err := runtime.Heap.Allocate(64, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(buffer, []byte("%*d|%.*d\x00")))

	preparePublicAPICall(t, runtime, "MC_knlSprintk", buffer+32, buffer, 0x7fffffff, 5, 0x7fffffff, 6)
	formatted, err := runtime.formatPrintf([]byte("%*d"), 2)
	check(t, err)
	if len(formatted) > int(maxWIPIString) {
		t.Fatalf("%%*d produced %d bytes", len(formatted))
	}
	preparePublicAPICall(t, runtime, "MC_knlSprintk", buffer+32, buffer, 0x7fffffff, 5)
	formatted, err = runtime.formatPrintf([]byte("%.*d"), 2)
	check(t, err)
	if len(formatted) > int(maxWIPIString) {
		t.Fatalf("%%.*d produced %d bytes", len(formatted))
	}

	if err := dispatchPublicAPIContext(t, t.Context(), runtime, "strncpy", buffer+32, buffer, 0x7fffffff); err == nil {
		t.Fatal("strncpy with a 2 GiB count succeeded")
	}

	runtime.MediaClips[buffer] = &wipiMediaClip{}
	if runtime.RaptorPutClipData(buffer, buffer, 0x7fffffff) {
		t.Fatal("a 2 GiB clip append succeeded")
	}
}
