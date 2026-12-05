package application

import (
	"context"
	"testing"

	raptorrt "github.com/mirusu400/aram-core/application/internal/raptor"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
)

// A held key repeats faster than a slow title takes key callbacks. The
// repeats it has not yet taken must not pile up behind one another
// (issue #671).
func TestRaptorHeldKeyDoesNotPileUpRepeatCallbacks(t *testing.T) {
	m := newSyntheticMachine(t)
	const handler = uint32(0x04000000)
	check(t, m.cpu.Map(handler, 0x1000, cpu.PermissionRead|cpu.PermissionWrite|cpu.PermissionExecute))
	check(t, m.cpu.WriteMemory(handler, []byte{
		0x00, 0x20, // movs r0, #0
		0x01, 0x30, // adds r0, #1
		0xff, 0x28, // cmp r0, #255
		0xfc, 0xd1, // bne loop
		0x70, 0x47, // bx lr
	}))
	// Each key callback needs about 750 instructions; a frame gives it 20.
	m.frameRunBudget = 20
	m.raptorFrameRunBudget = 20
	m.raptor = &raptorrt.Runtime{CPU: m.cpu, Public: m.wipi, Started: true, Clet: raptorrt.Clet{HandleEvent: handler | 1}}
	check(t, m.QueueInput(machinecore.InputEvent{Control: "up", Pressed: true}))
	most := 0
	for frame := 0; frame < 600; frame++ {
		check(t, m.StepFrame(context.Background()))
		most = max(most, len(m.raptor.CallbackTasks))
	}
	if most > 3 {
		t.Fatalf("a key held for 600 frames queued up to %d callbacks", most)
	}
}
