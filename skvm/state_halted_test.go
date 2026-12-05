package skvm

import (
	"encoding/binary"
	"testing"
)

// Whether a title has ended belongs to the state, not to the VM a state is
// loaded into (issue #672).
func TestVMStateDecidesWhetherTheTitleHasEnded(t *testing.T) {
	machine, err := New(map[string][]byte{"Game": syntheticClass(t)})
	check(t, err)
	version := func(state []byte) uint32 {
		return binary.LittleEndian.Uint32(state[len(vmStateMagic):])
	}
	running, err := machine.MarshalBinary()
	check(t, err)
	if got := version(running); got != vmStateVersion {
		t.Fatalf("a running VM was written as version %d", got)
	}

	// The title exits; loading the earlier state brings it back.
	machine.halted = true
	ended, err := machine.MarshalBinary()
	check(t, err)
	if got := version(ended); got != vmStateVersionHalted {
		t.Fatalf("an ended VM was written as version %d", got)
	}
	check(t, machine.UnmarshalBinary(running))
	if machine.Halted() {
		t.Fatal("a VM stayed ended after a state from before the exit was loaded")
	}

	// A state saved after the exit is still ended in a VM that was running.
	check(t, machine.UnmarshalBinary(ended))
	if !machine.Halted() {
		t.Fatal("a state saved after the title ended loaded as running")
	}

	corrupt := append([]byte(nil), running...)
	binary.LittleEndian.PutUint32(corrupt[len(vmStateMagic):], vmStateVersionHalted)
	if err := machine.UnmarshalBinary(corrupt); err == nil {
		t.Fatal("a version-4 body relabelled as version 5 was accepted")
	}
}
