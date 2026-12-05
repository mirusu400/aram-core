package wipi

import (
	"testing"

	machinecore "github.com/mirusu400/aram-core/core"
)

// A single synchronous guest call may legitimately run for longer than the
// adapter's frame budget. Settling it must not fault the machine after the
// guest code has already returned (issue #671).
func TestWIPILongSynchronousCallSettlesWithinTheFrameBudget(t *testing.T) {
	runtime := newPublicRuntime(t)
	for round := 0; round < 3; round++ {
		check(t, runtime.BeginServiceExecution())
		if err := runtime.FinishServiceExecution(machinecore.StatePaused, 500_000_000, ""); err != nil {
			t.Fatalf("settling a 500M-instruction call: %v", err)
		}
	}
}
