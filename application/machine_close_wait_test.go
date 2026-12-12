package application

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
)

// Hold the CPU between entry and returning its stop result. The service
// coordinator and the CPU must remain usable until the run has unwound.
type heldRunBackend struct {
	cpu.Backend
	entered     chan struct{}
	release     chan struct{}
	closed      atomic.Bool
	once        sync.Once
	interrupted atomic.Bool
}

func (b *heldRunBackend) Run(ctx context.Context, pc uint32, mode cpu.Mode, budget uint64) cpu.Result {
	b.once.Do(func() {
		close(b.entered)
		<-b.release
	})
	if b.interrupted.Load() {
		return cpu.Result{PC: pc, Reason: cpu.StopRequested, Err: cpu.ErrStopped}
	}
	return b.Backend.Run(ctx, pc, mode, budget)
}

func (b *heldRunBackend) Stop() error {
	b.interrupted.Store(true)
	return b.Backend.Stop()
}

func (b *heldRunBackend) Close() error {
	b.closed.Store(true)
	return b.Backend.Close()
}

func TestCloseWaitsForARunInProgress(t *testing.T) {
	for _, tc := range []struct {
		name      string
		create    func(*testing.T) *Machine
		interrupt func(*Machine) error
	}{
		{"close", newSyntheticMachine, nil},
		{"stop", newSyntheticMachine, (*Machine).Stop},
		{"pause", newSyntheticMachine, (*Machine).Pause},
		{"close during Clet initialization", newSyntheticClet, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.create(t)
			backend := &heldRunBackend{Backend: m.cpu, entered: make(chan struct{}), release: make(chan struct{})}
			m.cpu = backend
			release := sync.OnceFunc(func() { close(backend.release) })
			defer release()
			started, closed := make(chan error, 1), make(chan error, 1)
			go func() { started <- m.Start(t.Context()) }()
			select {
			case <-backend.entered:
			case <-time.After(2 * time.Second):
				t.Fatal("CPU did not start")
			}
			if tc.interrupt != nil {
				check(t, tc.interrupt(m))
			}
			if err := m.SaveState(io.Discard); !errors.Is(err, ErrInvalidState) {
				t.Fatalf("save while in flight = %v", err)
			}
			if err := m.Reset(t.Context()); !errors.Is(err, ErrInvalidState) {
				t.Fatalf("reset while in flight = %v", err)
			}
			if err := m.StepFrame(t.Context()); !errors.Is(err, ErrInvalidState) {
				t.Fatalf("overlapping execution = %v", err)
			}
			go func() { closed <- m.Close() }()
			deadline := time.Now().Add(time.Second)
			for {
				m.mu.Lock()
				closing := m.closed
				m.mu.Unlock()
				if closing {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("Close did not start")
				}
				time.Sleep(time.Millisecond)
			}
			select {
			case err := <-closed:
				t.Fatalf("Close finished before CPU return: %v", err)
			case <-time.After(10 * time.Millisecond):
			}
			if backend.closed.Load() {
				t.Fatal("released the active CPU")
			}
			release()
			check(t, <-started)
			check(t, <-closed)
			if !backend.closed.Load() || m.State() != machinecore.StateStopped {
				t.Fatalf("closed = %t, state = %s", backend.closed.Load(), m.State())
			}
		})
	}
}

func TestCloseInsideExecutionDefersRelease(t *testing.T) {
	m := newSyntheticMachine(t)
	backend := &heldRunBackend{Backend: m.cpu}
	m.cpu = backend
	started := time.Now()
	check(t, m.execute(func() error {
		err := m.Close()
		if backend.closed.Load() {
			t.Error("self-Close released the active CPU")
		}
		return err
	}))
	if elapsed := time.Since(started); elapsed > closeRunWait+time.Second {
		t.Fatalf("Close waited %s for itself", elapsed)
	}
	if !backend.closed.Load() {
		t.Fatal("deferred close did not release the CPU")
	}
}

func TestCletPauseCompletesInitializerExactlyOnce(t *testing.T) {
	m := newSyntheticClet(t)
	b, release, result := holdInitializer(t, m)
	check(t, m.Pause())
	release()
	check(t, <-result)
	if b.interrupted.Load() || !m.clet.started || m.State() != machinecore.StatePaused {
		t.Fatalf("interrupted = %t, initialized = %t, state = %s", b.interrupted.Load(), m.clet.started, m.State())
	}
	check(t, m.SaveState(io.Discard))
	check(t, m.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}))
	stepClet(t, m, 1)
	if got := cletWord(t, m, 0x14); got != cletKeyPressEvent {
		t.Fatalf("post-pause event = %d", got)
	}
}

func TestStopWinsPendingPauseAndCompletesBeforeSave(t *testing.T) {
	m := newSyntheticClet(t)
	_, release, result := holdInitializer(t, m)
	check(t, m.Pause())
	check(t, m.Stop())
	release()
	check(t, <-result)
	adapter, err := m.wipi.Services.Coordinator.Adapter(m.wipi.ServiceOwner)
	check(t, err)
	if m.State() != machinecore.StateStopped || adapter.Lifecycle != shared.LifecycleStopped {
		t.Fatalf("state = %s, service lifecycle = %v", m.State(), adapter.Lifecycle)
	}
	check(t, m.SaveState(io.Discard))
}

func holdInitializer(t *testing.T, m *Machine) (*heldRunBackend, func(), <-chan error) {
	t.Helper()
	b := &heldRunBackend{Backend: m.cpu, entered: make(chan struct{}), release: make(chan struct{})}
	m.cpu = b
	release := sync.OnceFunc(func() { close(b.release) })
	t.Cleanup(release)
	result := make(chan error, 1)
	go func() { result <- m.Start(t.Context()) }()
	select {
	case <-b.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("initializer did not start")
	}
	return b, release, result
}
