package application

import (
	"bytes"
	"testing"
)

// A WIPI timer is a caller-owned 28-byte M_TIMER, and real titles keep it in
// their own BSS rather than on the public heap. A save state that recorded
// such a timer must load again; the check that rejected it as "not
// allocated" assumed every timer was a heap block.
func TestSaveStateRoundTripKeepsTimerOutsideHeap(t *testing.T) {
	machine := newSyntheticMachine(t)
	timer := machine.info.BSSAddress
	if machine.info.BSSSize < 32 {
		t.Fatalf("synthetic BSS too small for a timer: %d", machine.info.BSSSize)
	}
	dispatchPublicAPI(t, machine.wipi, "MC_knlDefTimer", timer, 0x02000001)
	if result := dispatchPublicAPI(
		t, machine.wipi, "MC_knlSetTimer", timer, 0, 500, 0, 0,
	); result.Low != 0 {
		t.Fatalf("MC_knlSetTimer = %d", int32(result.Low))
	}
	if machine.wipi.TimerServices[timer] == 0 {
		t.Fatal("timer service was not defined")
	}

	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))
	for address := range machine.wipi.Timers {
		delete(machine.wipi.Timers, address)
	}
	for address := range machine.wipi.TimerServices {
		delete(machine.wipi.TimerServices, address)
	}

	if err := machine.LoadState(bytes.NewReader(saved.Bytes())); err != nil {
		t.Fatalf("a timer in BSS must survive a save state: %v", err)
	}
	if _, ok := machine.wipi.Timers[timer]; !ok {
		t.Fatalf("restored timers = %+v", machine.wipi.Timers)
	}
	if machine.wipi.TimerServices[timer] == 0 {
		t.Fatalf("restored timer services = %+v", machine.wipi.TimerServices)
	}
}

// A timer descriptor that claims to sit on the public heap must still be a
// live heap allocation; relaxing the check for BSS must not relax it there.
func TestLoadStateRejectsTimerInFreeHeap(t *testing.T) {
	machine := newSyntheticMachine(t)
	timer, err := machine.wipi.Heap.Allocate(28, true)
	check(t, err)
	dispatchPublicAPI(t, machine.wipi, "MC_knlDefTimer", timer, 0x02000001)
	if result := dispatchPublicAPI(
		t, machine.wipi, "MC_knlSetTimer", timer, 0, 500, 0, 0,
	); result.Low != 0 {
		t.Fatalf("MC_knlSetTimer = %d", int32(result.Low))
	}
	// Free the block underneath the registered timer behind the kernel's
	// back, then save: the state now records a timer service at an
	// unallocated heap address. MC_knlFree itself cancels such a timer.
	if !machine.wipi.Heap.Release(timer) {
		t.Fatal("the timer block was not allocated")
	}
	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))
	if err := machine.LoadState(bytes.NewReader(saved.Bytes())); err == nil {
		t.Fatal("a timer at a freed heap address loaded")
	}
}

func TestSaveStateRoundTripWithHeapTimer(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		mode := "embedded active timer"
		if cancel {
			mode = "cancel and free"
		}
		t.Run(mode, func(t *testing.T) {
			m := newSyntheticMachine(t)
			block := dispatchPublicAPI(t, m.wipi, "MC_knlCalloc", 64).Low
			timer := block + 8
			dispatchPublicAPI(t, m.wipi, "MC_knlDefTimer", timer, 0x02000001)
			if ret := dispatchPublicAPI(t, m.wipi, "MC_knlSetTimer", timer, 0, 500, 0, 0); ret.Low != 0 {
				t.Fatalf("set timer = %d", int32(ret.Low))
			}
			if cancel {
				dispatchPublicAPI(t, m.wipi, "MC_knlUnsetTimer", timer)
				dispatchPublicAPI(t, m.wipi, "MC_knlFree", block)
			}
			var saved bytes.Buffer
			check(t, m.SaveState(&saved))
			check(t, m.LoadState(bytes.NewReader(saved.Bytes())))
			_, active := m.wipi.Timers[timer]
			if active == cancel || (m.wipi.TimerServices[timer] != 0) == cancel {
				t.Fatalf("restored timer active=%t service=%v", active, m.wipi.TimerServices[timer])
			}
		})
	}
}

// Freeing the block an armed timer lives in cancels the timer, so the session
// stays resumable: the state used to save and then refuse to load.
func TestFreeingAnArmedTimerBlockKeepsTheStateLoadable(t *testing.T) {
	machine := newSyntheticMachine(t)
	block := dispatchPublicAPI(t, machine.wipi, "MC_knlCalloc", 64).Low
	timer := block + 8
	other, err := machine.wipi.Heap.Allocate(28, true)
	check(t, err)
	for _, address := range []uint32{timer, other} {
		dispatchPublicAPI(t, machine.wipi, "MC_knlDefTimer", address, 0x02000001)
		if result := dispatchPublicAPI(t, machine.wipi, "MC_knlSetTimer", address, 0, 500, 0, 0); result.Low != 0 {
			t.Fatalf("MC_knlSetTimer = %d", int32(result.Low))
		}
	}
	dispatchPublicAPI(t, machine.wipi, "MC_knlFree", block)
	if _, armed := machine.wipi.Timers[timer]; armed || machine.wipi.TimerServices[timer] != 0 {
		t.Fatal("the timer in the freed block is still armed")
	}
	if _, armed := machine.wipi.Timers[other]; !armed {
		t.Fatal("a timer outside the freed block was cancelled")
	}
	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))
	if err := machine.LoadState(bytes.NewReader(saved.Bytes())); err != nil {
		t.Fatalf("the state no longer loads: %v", err)
	}
}
