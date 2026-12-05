package application

import (
	"testing"

	machinecore "github.com/mirusu400/aram-core/core"
)

// The API-name lists range over maps the guest writes to, and a run holds no
// lock. Asked during a run they answer nothing, as the frame statistics do
// (issue #675).
func TestAPINameListsAnswerNothingDuringARun(t *testing.T) {
	machine := newSyntheticMachine(t)
	machine.mu.Lock()
	previous := machine.state
	machine.state = machinecore.StateRunning
	machine.mu.Unlock()
	if names := machine.WIPIUnimplementedAPIs(); names != nil {
		t.Fatalf("unimplemented names read during a run: %v", names)
	}
	if names := machine.WIPIObservedAPIs(); names != nil {
		t.Fatalf("observed names read during a run: %v", names)
	}
	machine.mu.Lock()
	machine.state = previous
	machine.mu.Unlock()
}
