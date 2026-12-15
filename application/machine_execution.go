package application

import (
	"context"
	"errors"
	"fmt"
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
	defer func() { err = m.finishExecution(err) }()
	return run()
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
