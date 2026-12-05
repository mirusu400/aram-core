package application

import (
	"bytes"
	"context"
	"errors"
	"testing"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
)

type failingMemoryBackend struct {
	cpu.Backend
	fail bool
}

func (b *failingMemoryBackend) WriteMemory(address uint32, data []byte) error {
	if b.fail {
		return errors.New("synthetic host write failure")
	}
	return b.Backend.WriteMemory(address, data)
}

// A load that fails after it has begun replacing the machine leaves neither
// the old session nor the saved one. The machine must stop, not keep running
// the mixture (issue #671).
func TestLoadStateFaultsTheMachineWhenRestoreFailsPartWay(t *testing.T) {
	machine := newInputMinigame(t)
	check(t, machine.StepFrame(context.Background()))
	check(t, machine.Pause())
	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))

	backend := &failingMemoryBackend{Backend: machine.cpu, fail: true}
	machine.cpu = backend
	if err := machine.LoadState(bytes.NewReader(saved.Bytes())); err == nil {
		t.Fatal("load succeeded with a failing host write")
	}
	if machine.State() != machinecore.StateFaulted {
		t.Fatalf("machine state after a part-way load = %s", machine.State())
	}
	// A complete load afterwards recovers the session.
	backend.fail = false
	check(t, machine.LoadState(bytes.NewReader(saved.Bytes())))
	if machine.State() == machinecore.StateFaulted {
		t.Fatal("a complete load left the machine faulted")
	}
}
