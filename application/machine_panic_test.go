package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
)

// panickingBackend is a CPU backend with a defect in it: one of its calls
// panics, the way an index out of range anywhere under an execution does.
type panickingBackend struct {
	cpu.Backend
	onReadRegister bool
	onRun          bool
}

func (b *panickingBackend) ReadRegister(id uint32) (uint32, error) {
	if b.onReadRegister {
		panic("injected defect in ReadRegister")
	}
	return b.Backend.ReadRegister(id)
}

func (b *panickingBackend) Run(ctx context.Context, pc uint32, mode cpu.Mode, budget uint64) cpu.Result {
	if b.onRun {
		var table []int
		_ = table[pc&3] // a runtime error rather than an explicit panic
	}
	return b.Backend.Run(ctx, pc, mode, budget)
}

// mustReturn fails the test if a call on the machine does not come back: a
// machine whose mutex was left locked answers nothing ever again.
func mustReturn(t *testing.T, what string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return: the machine mutex is still locked", what)
	}
}

func expectPanicFault(t *testing.T, machine *Machine, err error, value, site string) {
	t.Helper()
	var fault *PanicError
	if !errors.As(err, &fault) {
		t.Fatalf("execution error = %v, want a *PanicError", err)
	}
	if !strings.Contains(fault.Error(), value) {
		t.Errorf("fault %q does not carry the panic value %q", fault, value)
	}
	if !strings.Contains(fault.Site, site) {
		t.Errorf("fault site = %q, want the panicking function %q", fault.Site, site)
	}
	if !strings.Contains(string(fault.Stack), site) {
		t.Errorf("fault stack does not show %q", site)
	}
	mustReturn(t, "State", func() {
		if state := machine.State(); state != machinecore.StateFaulted {
			t.Errorf("state after a panic = %s, want faulted", state)
		}
	})
	mustReturn(t, "LastResult", func() {
		result := machine.LastResult()
		if result.Reason != cpu.StopFault || !errors.Is(result.Err, error(fault)) {
			t.Errorf("last result after a panic = %+v", result)
		}
	})
	// The machine is faulted, not wedged: it refuses to run and still closes.
	mustReturn(t, "Resume", func() {
		if err := machine.Resume(); !errors.Is(err, ErrInvalidState) {
			t.Errorf("Resume on the faulted machine = %v, want ErrInvalidState", err)
		}
	})
	mustReturn(t, "Close", func() { check(t, machine.Close()) })
}

// runSlice reads the registers with the machine mutex held and unlocks it by
// hand. A panic there used to unwind into finishExecution, which locked the
// mutex its own goroutine still held and never returned (issue #689).
func TestMachinePanicWhileHoldingItsMutexFaultsInsteadOfDeadlocking(t *testing.T) {
	defer func(previous time.Duration) { executionPanicLockWait = previous }(executionPanicLockWait)
	executionPanicLockWait = 50 * time.Millisecond

	machine := newSyntheticMachine(t)
	check(t, machine.Start(context.Background()))
	machine.cpu = &panickingBackend{Backend: machine.cpu, onReadRegister: true}

	var err error
	mustReturn(t, "Resume", func() { err = machine.Resume() })
	expectPanicFault(t, machine, err, "injected defect in ReadRegister", "panickingBackend).ReadRegister")
}

// Outside the mutex a panic ended the process. It is the same defect and
// gets the same answer.
func TestMachinePanicDuringARunFaultsTheMachine(t *testing.T) {
	machine := newSyntheticMachine(t)
	check(t, machine.Start(context.Background()))
	machine.cpu = &panickingBackend{Backend: machine.cpu, onRun: true}

	started := time.Now()
	var err error
	mustReturn(t, "Resume", func() { err = machine.Resume() })
	if waited := time.Since(started); waited > executionPanicLockWait/2 {
		t.Errorf("a panic outside the mutex waited %v for it", waited)
	}
	expectPanicFault(t, machine, err, "index out of range", "panickingBackend).Run")
	var runtimeError interface{ RuntimeError() }
	if !errors.As(err, &runtimeError) {
		t.Errorf("error %v does not unwrap to the runtime error that was raised", err)
	}
}
