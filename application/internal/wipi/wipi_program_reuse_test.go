package wipi

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// A title that launches a helper program and stops it, over and over, must be
// able to keep doing so: ended programs used to hold their table entries for
// the whole session (issue #671).
func TestWIPIExecuteReusesStoppedProgramEntries(t *testing.T) {
	runtime := newPublicRuntime(t)
	execName, err := runtime.Heap.Allocate(16, true)
	check(t, err)
	if _, err := runtime.writeCString(execName, []byte("wipi-app"), -1); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 4*wipiMaxPrograms; round++ {
		child := int32(dispatchPublicAPI(t, runtime, "MC_knlExecute", execName, 0).Low)
		if child <= 0 {
			t.Fatalf("launch %d returned %d with %d table entries", round, child, len(runtime.Programs))
		}
		if stopped := int32(dispatchPublicAPI(t, runtime, "MC_knlProgramStop", uint32(child)).Low); stopped != 0 {
			t.Fatalf("stop of launch %d returned %d", round, stopped)
		}
	}
	if len(runtime.Programs) > wipiMaxPrograms {
		t.Fatalf("program table holds %d entries", len(runtime.Programs))
	}
	var buffer bytes.Buffer
	check(t, WriteState(runtime, runtime.CPU, guest.NewStateWriter(&buffer)))
	decoder := guest.StateDecoder{Reader: bytes.NewReader(buffer.Bytes())}
	if _, err := ParseState(runtime, &decoder); err != nil {
		t.Fatalf("state after many launches does not load: %v", err)
	}
}
