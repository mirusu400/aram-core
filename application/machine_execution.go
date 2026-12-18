package application

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
)

// A single public call can run several CPU slices, callbacks and service
// transitions. The guest state alone cannot tell Close when all of them have
// returned. All fields are protected by Machine.mu.
type machineExecution struct {
	active       bool
	initializing bool
	startedAt    time.Duration
	target       machinecore.State
	done         chan struct{} // allocated only on interruption
	closeErr     error
}

func (m *Machine) execute(run func() error) (err error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return cpu.ErrClosed
	}
	if m.execution.active {
		m.mu.Unlock()
		return fmt.Errorf("execution already in progress: %w", ErrInvalidState)
	}
	m.execution.active = true
	m.execution.startedAt = m.guestTimeLocked()
	m.mu.Unlock()
	defer func() {
		if value := recover(); value != nil {
			err = m.faultFromPanic(value, panicSite(), debug.Stack())
		}
		err = m.finishExecution(err)
	}()
	return run()
}

// PanicError reports a Go panic raised while a machine was executing: an
// index out of range, a nil dereference, or any other defect in the core
// that a title managed to reach. The machine is left faulted, as it is after
// a guest fault, and the caller gets this in place of a process that ends.
type PanicError struct {
	// Value is what was passed to panic.
	Value any
	// Site names the function and line that panicked, when the stack still
	// showed it.
	Site string
	// Stack is the executing goroutine's stack at the panic.
	Stack []byte
}

func (e *PanicError) Error() string {
	if e.Site == "" {
		return fmt.Sprintf("internal error during execution: %v", e.Value)
	}
	return fmt.Sprintf("internal error during execution: %v (%s)", e.Value, e.Site)
}

// Unwrap exposes a panic that carried an error, a runtime.Error included.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// panicSite names the frame that panicked. It must run in the deferred call
// that recovered: the frames above it are the panicking ones until that call
// returns.
func panicSite() string {
	var callers [64]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(1, callers[:])])
	panicking := false
	for {
		frame, more := frames.Next()
		switch {
		case frame.Function == "runtime.gopanic":
			panicking = true
		case panicking && !strings.HasPrefix(frame.Function, "runtime."):
			function := strings.TrimPrefix(frame.Function, "github.com/mirusu400/aram-core/")
			return fmt.Sprintf("%s, line %d", function, frame.Line)
		}
		if !more {
			return ""
		}
	}
}

// executionPanicLockWait is how long a recovered execution waits for m.mu
// before it concludes that the panic itself left the mutex locked.
var executionPanicLockWait = time.Second

// lockAfterPanic returns with m.mu held, whoever held it before.
//
// Much of an execution runs with m.mu locked and unlocked by hand, so a
// panic in such a stretch unwinds with the mutex still locked. Nothing
// records who holds it, and the two cases look alike from here: either this
// goroutine left it locked, or another one is inside a short call of its
// own. While an execution is active every other holder only reads a field
// or copies a frame (saving and loading state are refused), so it lets go
// within microseconds. A mutex still locked after executionPanicLockWait was
// left by the panic, and this goroutine carries on as its holder.
//
// Before this, finishExecution locked a mutex its own goroutine still held.
// That never returns: the emulation stopped without a message, and every
// call that needs the machine, the frontend's included, waited behind it
// (issue #689).
func (m *Machine) lockAfterPanic() {
	deadline := time.Now().Add(executionPanicLockWait)
	for !m.mu.TryLock() {
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func (m *Machine) faultFromPanic(value any, site string, stack []byte) error {
	fault := &PanicError{Value: value, Site: site, Stack: stack}
	m.lockAfterPanic()
	defer m.mu.Unlock()
	m.state = machinecore.StateFaulted
	m.lastResult = cpu.Result{Reason: cpu.StopFault, Err: fault}
	m.faultServicesAfterPanicLocked(fault.Error())
	return fault
}

// faultServicesAfterPanicLocked tells the service coordinators what every
// other fault path tells them. The services may be what panicked, so a
// second panic in here is dropped: the machine is faulted either way.
func (m *Machine) faultServicesAfterPanicLocked(message string) {
	defer func() { _ = recover() }()
	message = strings.ToValidUTF8(strings.ReplaceAll(message, "\x00", ""), "")
	if len(message) > 1024 {
		message = strings.ToValidUTF8(message[:1024], "")
	}
	if m.wipi != nil && m.wipi.Services != nil {
		_ = m.wipi.Services.Coordinator.Fault(
			m.wipi.ServiceOwner,
			message,
			m.wipi.Services.Clock.Monotonic(),
			m.wipi.Services.Events,
		)
	}
	if m.ktf != nil && m.ktf.Services != nil {
		_ = m.ktf.Services.Coordinator.Fault(
			m.ktf.ServiceOwner,
			message,
			m.ktf.Services.Clock.Monotonic(),
			m.ktf.Services.Events,
		)
	}
}

// Only interruptions at a resumable instruction boundary qualify. A trap or
// failed context restore can also wrap cancellation, but is a guest fault.
func interruptedSlice(reason cpu.StopReason, err error) bool {
	return reason == cpu.StopRequested && (errors.Is(err, cpu.ErrStopped) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

func (m *Machine) finishExecution(err error) error {
	m.mu.Lock()
	target, done := m.execution.target, m.execution.done
	m.execution = machineExecution{}
	closing := m.closed
	// Keep the stop reason and PC, and return context errors to the caller.
	// A subsequent SaveState must not treat the interruption as a pending fault.
	if (m.state == machinecore.StatePaused || m.state == machinecore.StateStopped) &&
		interruptedSlice(m.lastResult.Reason, m.lastResult.Err) {
		m.lastResult.Err = nil
	}
	if target != machinecore.StateEmpty && m.state != machinecore.StateFaulted {
		if errors.Is(err, cpu.ErrStopped) {
			err = nil
		}
		if !closing {
			switch {
			case target == machinecore.StateStopped && m.state != machinecore.StateStopped:
				err = errors.Join(err, m.stopLocked())
			default:
				m.beginAudioGeneration(m.guestTimeLocked())
			}
		}
	}
	m.mu.Unlock()
	if closing {
		closeErr := m.closeResources()
		m.mu.Lock()
		m.execution.closeErr = closeErr
		m.mu.Unlock()
	}
	if done != nil {
		close(done)
	}
	return err
}

func (m *Machine) requestedStopLocked(err error) bool {
	return m.execution.target == machinecore.StateStopped && errors.Is(err, cpu.ErrStopped)
}

// Only the execution owner may transition guest services or read their clock
// while a slice is active. Stop can be requested just before Backend.Run
// clears its stop flag, so repeat it until this particular call has left.
func (m *Machine) interruptLocked(target machinecore.State) error {
	// A synchronous initializer has no resumable CPU context. Honor a pause
	// immediately after it returns, before the first frame. Stop and Close
	// can still interrupt it because they never resume a partial initializer.
	if target == machinecore.StatePaused && m.execution.initializing {
		if m.execution.target != machinecore.StateStopped {
			m.execution.target = target
		}
		return nil
	}
	err := m.cpu.Stop()
	if err != nil && !m.closed {
		return err
	}
	if m.execution.target != machinecore.StateStopped {
		m.execution.target = target
	}
	if m.execution.done == nil {
		done := make(chan struct{})
		m.execution.done = done
		go m.repeatStop(done)
	}
	return err
}

func (m *Machine) repeatStop(done <-chan struct{}) {
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			m.mu.Lock()
			if m.execution.done != done {
				m.mu.Unlock()
				return
			}
			_ = m.cpu.Stop()
			m.mu.Unlock()
		}
	}
}

// A Close made by a guest callback cannot wait for its own return. If the
// wait expires, the execution still owns cleanup and will release resources
// when it unwinds.
const closeRunWait = 2 * time.Second

func (m *Machine) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	if !m.execution.active {
		m.mu.Unlock()
		return m.closeResources()
	}
	_ = m.interruptLocked(machinecore.StateStopped)
	done := m.execution.done
	m.mu.Unlock()
	select {
	case <-done:
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.execution.closeErr
	case <-time.After(closeRunWait):
		return nil
	}
}
