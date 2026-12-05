package application

import (
	"sync/atomic"
	"testing"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
)

// Close does not release the backend while a run in another goroutine is
// still inside it (issue #675).
func TestCloseWaitsForARunInProgress(t *testing.T) {
	machine := newSyntheticMachine(t)
	machine.mu.Lock()
	machine.state = machinecore.StateRunning
	machine.mu.Unlock()

	var left atomic.Bool
	go func() {
		// The run notices the stop request and puts the state back.
		time.Sleep(40 * time.Millisecond)
		machine.mu.Lock()
		left.Store(true)
		machine.state = machinecore.StatePaused
		machine.mu.Unlock()
	}()
	check(t, machine.Close())
	if !left.Load() {
		t.Fatal("Close released the backend while the run was still inside it")
	}

	// A Close made from inside the run cannot wait for itself for ever.
	stuck := newSyntheticMachine(t)
	stuck.mu.Lock()
	stuck.state = machinecore.StateRunning
	stuck.mu.Unlock()
	started := time.Now()
	check(t, stuck.Close())
	if elapsed := time.Since(started); elapsed > closeRunWait+time.Second {
		t.Fatalf("Close waited %s for a run that never ends", elapsed)
	}
}
