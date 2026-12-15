package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/application/internal/gvmhost"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/debugkit"
)

func resumableGVM(t *testing.T, data []byte) *gvmMachine {
	t.Helper()
	m := newOperationalFixture(t, data)
	m.source.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// Interrupt the guest at an instruction boundary without racing a wall clock.
type gvmCancelContext struct {
	context.Context
	cancel context.CancelFunc
	after  func() bool
}

func (c gvmCancelContext) Err() error {
	if c.after() {
		c.cancel()
	}
	return c.Context.Err()
}

func cancelGVMAfter(t *testing.T, after func() bool) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return gvmCancelContext{ctx, cancel, after}
}

func saveAndLoadGVM(t *testing.T, m *gvmMachine) {
	t.Helper()
	var saved bytes.Buffer
	check(t, m.SaveState(&saved))
	check(t, m.LoadState(&saved))
}

func TestGVMResumesInterruptedStartAndTimer(t *testing.T) {
	ctx := context.Background()
	m := resumableGVM(t, gvmOperationalArchive(t))
	startPC := m.vm.PC()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.Start(cancelled); !errors.Is(err, context.Canceled) || m.State() != machinecore.StateReady || m.vm.PC() != startPC {
		t.Fatalf("pre-canceled start: %v, state=%s PC=%d", err, m.State(), m.vm.PC())
	}
	if err := m.Start(cancelGVMAfter(t, func() bool { return m.vm.PC() != startPC })); !errors.Is(err, context.Canceled) || m.State() != machinecore.StateReady || m.progress.Instructions != 1 {
		t.Fatalf("interrupted start: %v, state=%s progress=%+v", err, m.State(), m.progress)
	}
	saveAndLoadGVM(t, m)
	check(t, m.Start(ctx))
	if err := m.StepFrame(cancelled); !errors.Is(err, context.Canceled) || m.timer.frame != 0 || !m.vm.Halted() {
		t.Fatalf("pre-canceled step: %v, timer frame=%d halted=%t", err, m.timer.frame, m.vm.Halted())
	}
	interrupted := cancelGVMAfter(t, func() bool { return !m.vm.Halted() && uint32(m.vm.PC()) > m.eventEntry })
	if err := m.StepFrame(interrupted); !errors.Is(err, context.Canceled) || m.progress.Instructions != 1 {
		t.Fatalf("interrupted timer: %v, progress=%+v", err, m.progress)
	}
	check(t, m.Pause())
	saveAndLoadGVM(t, m)
	check(t, m.Resume())
	check(t, m.StepFrame(ctx))
	if m.timer.frame != 1 || m.GuestTime() != gvmFrameDuration || m.GVMPresentCount() != 1 || m.lastResult.Instructions != 4 {
		t.Fatalf("timer frame=%d time=%v presents=%d instructions=%d", m.timer.frame, m.GuestTime(), m.GVMPresentCount(), m.lastResult.Instructions)
	}
}

func TestGVMResumesInterruptedKeysInOrder(t *testing.T) {
	data := gvmEntryArchive(t, map[int][]byte{0x1c: {0xff}, 0x22: {0x05, 0, 0x57, 0x78, 0xff}}, 16, "unused")
	m := resumableGVM(t, data)
	ctx := context.Background()
	check(t, m.Start(ctx))
	const at = 5 * time.Millisecond
	for _, control := range []string{"num1", "num2"} {
		check(t, m.QueueInput(machinecore.InputEvent{Control: control, Pressed: true, At: at}))
	}
	saveAndLoadGVM(t, m) // The existing v3 queue layout still loads.
	interrupted := cancelGVMAfter(t, func() bool { return m.progress.InputCode != 0 && uint32(m.vm.PC()) > m.inputEntry })
	if err := m.StepFrame(interrupted); !errors.Is(err, context.Canceled) || m.GuestTime() != at || m.inputDispatches != 0 {
		t.Fatalf("interrupted key: %v, time=%v dispatches=%d", err, m.GuestTime(), m.inputDispatches)
	}
	check(t, m.QueueInput(machinecore.InputEvent{Control: "num3", Pressed: true}))
	saveAndLoadGVM(t, m)
	check(t, m.StepFrame(ctx))
	if m.inputDispatches != 3 || m.lastInputCode != 3 || m.GVMPresentCount() != 3 || m.timer.frame != 1 || m.GuestTime() != gvmFrameDuration || len(m.pendingKeys) != 0 {
		t.Fatalf("dispatches=%d last=%d presents=%d timer frame=%d time=%v pending=%v", m.inputDispatches, m.lastInputCode, m.GVMPresentCount(), m.timer.frame, m.GuestTime(), m.pendingKeys)
	}
}

func TestGVMRestoresBrowserRequestWithFreshToken(t *testing.T) {
	data := gvmHostRequestArchive(t, []byte{0x05, 0, 0xc4, 0xff}, "http://example.invalid/")
	m := resumableGVM(t, data)
	check(t, m.Start(context.Background()))
	before := m.ExternalRequests()
	saveAndLoadGVM(t, m)
	after := m.ExternalRequests()
	if len(before) != 1 || len(after) != 1 || before[0].Target != after[0].Target || before[0].Sequence == after[0].Sequence || m.State() != machinecore.StateStopped {
		t.Fatalf("before=%v after=%v, state=%s", before, after, m.State())
	}
	m.ClearExternalRequests(before[0].Sequence)
	if len(m.ExternalRequests()) != 1 {
		t.Fatal("old acknowledgement cleared restored request")
	}
	m.ClearExternalRequests(after[0].Sequence)
	if len(m.ExternalRequests()) != 0 {
		t.Fatal("restored request was not acknowledged")
	}
}

func TestRepeatedLoadChangesAudioGeneration(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func(*testing.T) machinecore.Machine
	}{
		{"Clet", func(t *testing.T) machinecore.Machine {
			m := newSyntheticClet(t)
			check(t, m.Start(context.Background()))
			stepClet(t, m, 2)
			return m
		}},
		{"SKVM", func(t *testing.T) machinecore.Machine {
			data := syntheticSKVMPackage(t)
			m, err := NewFactory().Create(context.Background(), machinecore.Source{Name: "game.zip", ReaderAt: bytes.NewReader(data), Size: int64(len(data))})
			check(t, err)
			check(t, m.Start(context.Background()))
			check(t, m.StepFrame(context.Background()))
			return m
		}},
		{"GVM", func(t *testing.T) machinecore.Machine { return gvmTickedMachine(t) }},
		{"GNEX32", func(t *testing.T) machinecore.Machine {
			m := newApplicationGNEX32PersistenceMachine(t)
			m.source.SHA256 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := tc.new(t)
			defer m.Close()
			var saved bytes.Buffer
			check(t, m.SaveState(&saved))
			check(t, m.LoadState(bytes.NewReader(saved.Bytes())))
			a := m.DrainAudio()
			check(t, m.LoadState(bytes.NewReader(saved.Bytes())))
			b := m.DrainAudio()
			if a.Generation == 0 || a.Generation == b.Generation {
				t.Errorf("two consecutive loads: %d then %d", a.Generation, b.Generation)
			}
		})
	}
}

func TestGVMDebugSessionRestoresFrameAndTime(t *testing.T) {
	m := resumableGVM(t, gvmOperationalArchive(t))
	s, err := debugkit.New(m, debugkit.Options{})
	check(t, err)
	check(t, s.Start(t.Context()))
	check(t, s.Step(t.Context(), 60))
	before := s.Status()
	path := filepath.Join(t.TempDir(), "slot")
	check(t, s.SaveState(path))
	check(t, s.Step(t.Context(), 7))
	check(t, s.LoadState(path))
	after := s.Status()
	if before.Frame != 60 || before.ElapsedMS != (60*gvmFrameDuration).Milliseconds() || after.Frame != before.Frame || after.ElapsedMS != before.ElapsedMS || before.Screen != after.Screen {
		t.Fatalf("before=%+v, after=%+v", before, after)
	}
}

func TestGVMResumesRemainingTimersWithRotatedDisplay(t *testing.T) {
	m := resumableGVM(t, gvmOperationalArchive(t))
	m.orientation = gvmhost.DisplayOrientationAlternate
	check(t, m.Reset(t.Context()))
	check(t, m.Start(t.Context()))
	check(t, m.timer.RequestGVMTimerMode(1, 10, 1))
	check(t, m.timer.RequestGVMTimerMode(2, 10, 1))
	interrupted := cancelGVMAfter(t, func() bool {
		return m.progress.SlotsDone == 2 && !m.vm.Halted() && uint32(m.vm.PC()) > m.eventEntry
	})
	if err := m.StepFrame(interrupted); !errors.Is(err, context.Canceled) || m.GVMPresentCount() != 1 {
		t.Fatalf("second timer: %v, presents=%d", err, m.GVMPresentCount())
	}
	before := m.Framebuffer().Bounds()
	saveAndLoadGVM(t, m)
	check(t, m.StepFrame(t.Context()))
	if m.timer.frame != 1 || m.GVMPresentCount() != 3 || m.Framebuffer().Bounds() != before {
		t.Fatalf("timer frame=%d, presents=%d, bounds=%v, want %v", m.timer.frame, m.GVMPresentCount(), m.Framebuffer().Bounds(), before)
	}
}

func TestGVMResumesEndAtFrameBoundary(t *testing.T) {
	data := gvmEntryArchive(t, map[int][]byte{0x1c: {0xff}, 0x1e: {0x05, 0, 0x57, 0x78, 0xff}}, 16, "unused")
	m := resumableGVM(t, data)
	check(t, m.Start(t.Context()))
	check(t, m.QueueInput(machinecore.InputEvent{Control: "end", Pressed: true, At: gvmFrameDuration}))
	interrupted := cancelGVMAfter(t, func() bool { return m.hostRequests.close && uint32(m.vm.PC()) > m.endEntry })
	if err := m.StepFrame(interrupted); !errors.Is(err, context.Canceled) || m.GuestTime() != gvmFrameDuration {
		t.Fatalf("interrupted END: %v, time=%v", err, m.GuestTime())
	}
	saveAndLoadGVM(t, m)
	check(t, m.StepFrame(t.Context()))
	if m.State() != machinecore.StateStopped || m.GuestTime() != gvmFrameDuration || m.GVMPresentCount() != 1 {
		t.Fatalf("END state=%v time=%v presents=%d", m.State(), m.GuestTime(), m.GVMPresentCount())
	}
}

func TestGVMInvalidDispatchAndRequestLeaveLiveStateIntact(t *testing.T) {
	data := gvmHostRequestArchive(t, []byte{0x05, 0, 0xc4, 0xff}, "http://example.invalid/")
	m := resumableGVM(t, data)
	check(t, m.Start(t.Context()))
	active := m.ExternalRequests()
	if len(active) != 1 {
		t.Fatal(active)
	}
	var slot bytes.Buffer
	check(t, m.SaveState(&slot))
	saved, err := m.parseGVMState(slot.Bytes())
	check(t, err)
	checkRejected := func(bad gvmSavedState) {
		t.Helper()
		state := encodeGVMStateForTest(t, m, gvmMachineStateVersion, bad)
		if err := m.LoadState(bytes.NewReader(state)); err == nil {
			t.Fatal("invalid GVM state accepted")
		}
		var current bytes.Buffer
		check(t, m.SaveState(&current))
		if after := m.ExternalRequests(); len(after) != 1 || after[0].Sequence != active[0].Sequence || !bytes.Equal(slot.Bytes(), current.Bytes()) {
			t.Fatal("rejected save changed the host session or guest state")
		}
	}
	bad := saved
	bad.Progress.SlotsDone = 4
	checkRejected(bad)
	bad = saved
	bad.Requests[0].Sequence = 0
	checkRejected(bad)
}
