package ktf

import (
	"bytes"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// Loading an earlier state into a runtime that has since run on must not hold
// the guest clock at the later time it had reached: currentTimeMillis then
// stood still until emulated time caught up, and with it everything a title
// paces by elapsed time (issue #667).
func TestKTFClockFollowsRestoredTime(t *testing.T) {
	runtime := newTestRuntime(t)
	savedTick := runtime.TickMS
	var state bytes.Buffer
	check(t, WriteState(runtime, runtime.CPU, true, guest.NewStateWriter(&state)))

	runtime.TickMS = savedTick + 3_600_000
	if got := runtime.monotonicReadMS(); got != savedTick+3_600_000 {
		t.Fatalf("clock before restore = %d", got)
	}

	decoder := guest.StateDecoder{Reader: bytes.NewReader(state.Bytes())}
	saved, err := ParseState(runtime, &decoder)
	check(t, err)
	started := false
	check(t, RestoreState(runtime, runtime.CPU, saved, &started))
	if got := runtime.monotonicReadMS(); got != savedTick {
		t.Fatalf("clock after restoring tick %d = %d", savedTick, got)
	}
}
