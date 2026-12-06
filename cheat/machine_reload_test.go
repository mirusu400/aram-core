package cheat

import (
	"bytes"
	"context"
	"testing"

	machinecore "github.com/mirusu400/aram-core/core"
)

// reloadingMachine loads its application again during a frame, as an
// application machine does when a widened title faults during start-up: guest
// memory comes back without any patch.
type reloadingMachine struct {
	*mutatingMachine
	generation uint64
	reload     bool
}

func (m *reloadingMachine) ImageGeneration() uint64 { return m.generation }

func (m *reloadingMachine) StepFrame(context.Context) error {
	if m.reload {
		m.reload = false
		m.generation++
		return m.memory.WriteMemory(testMemoryBase, []byte{0, 0})
	}
	return nil
}

func TestWrappedMachineReappliesCodesAfterTheMachineReloads(t *testing.T) {
	t.Parallel()
	memory := newTestMemory(4)
	target := &reloadingMachine{mutatingMachine: &mutatingMachine{
		memory: memory,
		state:  machinecore.StateReady,
	}}
	wrapped, err := Wrap(target, memory, testOptions(4))
	check(t, err)
	engine := wrapped.Cheats()
	if _, err := engine.AddCode(Code{ID: "persistent", Address: testMemoryBase + 1, Value: []byte{8}}); err != nil {
		t.Fatal(err)
	}
	check(t, engine.EnableCode("persistent"))
	engine.scan = &scanState{}
	target.reload = true
	check(t, wrapped.StepFrame(context.Background()))
	got, err := engine.ReadBytes(testMemoryBase, 2)
	check(t, err)
	if !bytes.Equal(got, []byte{0, 8}) {
		t.Fatalf("after reload = %v, want the enabled patch written again", got)
	}
	if engine.scan != nil {
		t.Fatal("a search baseline survived the machine reloading its memory")
	}
}
