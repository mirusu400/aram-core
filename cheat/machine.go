package cheat

import (
	"context"
	"fmt"
	"image"
	"io"

	machinecore "github.com/mirusu400/aram-core/core"
)

// Machine wraps a core machine and enforces enabled memory cheats at lifecycle
// boundaries. Freeze codes are reapplied after every emulated frame.
type Machine struct {
	machine machinecore.Machine
	engine  *Engine
}

func Wrap(
	machine machinecore.Machine,
	memory Memory,
	options Options,
) (*Machine, error) {
	engine, err := New(memory, options)
	if err != nil {
		return nil, err
	}
	return WrapWithEngine(machine, engine)
}

func WrapWithEngine(
	machine machinecore.Machine,
	engine *Engine,
) (*Machine, error) {
	if machine == nil {
		return nil, fmt.Errorf("cheat target machine is nil")
	}
	if engine == nil {
		return nil, fmt.Errorf("cheat engine is nil")
	}
	return &Machine{machine: machine, engine: engine}, nil
}

func (m *Machine) Cheats() *Engine {
	return m.engine
}

// Unwrap returns the wrapped machine so a host can probe the optional
// interfaces this wrapper does not restate, such as image and diagnostic
// reporting. Guest execution and memory still belong to the wrapper: reaching
// through it for anything that runs or mutates the guest loses the guarantee
// that cheats stay serialized with execution.
func (m *Machine) Unwrap() machinecore.Machine {
	return m.machine
}

func (m *Machine) Load(ctx context.Context, source machinecore.Source) error {
	return m.engine.runMachineAndResetScan(
		func() error { return m.machine.Load(ctx, source) },
		applyAllEnabled,
	)
}

func (m *Machine) State() machinecore.State {
	return m.machine.State()
}

func (m *Machine) Start(ctx context.Context) error {
	return m.runGuest(func() error { return m.machine.Start(ctx) })
}

func (m *Machine) Pause() error {
	return m.engine.runMachine(m.machine.Pause, applyNone)
}

func (m *Machine) Resume() error {
	return m.engine.runMachine(m.machine.Resume, applyFrozen)
}

func (m *Machine) Stop() error {
	return m.engine.runMachineAndResetScan(m.machine.Stop, applyNone)
}

func (m *Machine) Reset(ctx context.Context) error {
	return m.engine.runMachineAndResetScan(
		func() error { return m.machine.Reset(ctx) },
		applyAllEnabled,
	)
}

func (m *Machine) StepFrame(ctx context.Context) error {
	return m.runGuest(func() error { return m.machine.StepFrame(ctx) })
}

func (m *Machine) runGuest(action func() error) error {
	m.engine.mu.Lock()
	defer m.engine.mu.Unlock()
	generation := imageGeneration(m.machine)
	err := action()
	// Frame yields retain the baseline, but a guest that exits from Start or
	// StepFrame ends its search.
	if m.machine.State() == machinecore.StateStopped {
		m.engine.scan = nil
	}
	if imageGeneration(m.machine) != generation {
		// The machine loaded its application again by itself: guest memory
		// holds none of the enabled patches, and no search baseline describes
		// it any more.
		m.engine.scan = nil
		if err != nil {
			return err
		}
		return m.engine.reapplyEnabledLocked()
	}
	if err != nil {
		return err
	}
	return m.engine.applyFrozenLocked()
}

// imageReloader is a machine that can load its application again by itself,
// as an application machine does when a widened title faults during start-up.
type imageReloader interface {
	ImageGeneration() uint64
}

func imageGeneration(machine machinecore.Machine) uint64 {
	if reloader, ok := machine.(imageReloader); ok {
		return reloader.ImageGeneration()
	}
	return 0
}

func (m *Machine) QueueInput(event machinecore.InputEvent) error {
	return m.engine.runMachine(
		func() error { return m.machine.QueueInput(event) },
		applyNone,
	)
}

func (m *Machine) ReceiveHostEvent(event machinecore.HostEvent) error {
	receiver, ok := m.machine.(machinecore.HostEventReceiver)
	if !ok {
		return fmt.Errorf("loaded title does not accept host events")
	}
	return m.engine.runMachine(
		func() error { return receiver.ReceiveHostEvent(event) },
		applyNone,
	)
}

func (m *Machine) NetworkRequests() []machinecore.NetworkRequest {
	transport, ok := m.machine.(machinecore.NetworkTransportMachine)
	if !ok {
		return nil
	}
	return transport.NetworkRequests()
}

func (m *Machine) CompleteNetworkRequest(sequence uint64, success bool) error {
	transport, ok := m.machine.(machinecore.NetworkTransportMachine)
	if !ok {
		return fmt.Errorf("loaded title does not support network transport")
	}
	return m.engine.runMachine(
		func() error { return transport.CompleteNetworkRequest(sequence, success) },
		applyNone,
	)
}

func (m *Machine) ReceiveNetworkData(connection uint64, data []byte) error {
	transport, ok := m.machine.(machinecore.NetworkTransportMachine)
	if !ok {
		return fmt.Errorf("loaded title does not support network transport")
	}
	return m.engine.runMachine(
		func() error { return transport.ReceiveNetworkData(connection, data) },
		applyNone,
	)
}

func (m *Machine) DisconnectNetwork(connection uint64) error {
	transport, ok := m.machine.(machinecore.NetworkTransportMachine)
	if !ok {
		return fmt.Errorf("loaded title does not support network transport")
	}
	return m.engine.runMachine(
		func() error { return transport.DisconnectNetwork(connection) },
		applyNone,
	)
}

// ExternalRequests preserves the wrapped machine's host-action outbox. Both the
// read and the defensive copy are serialized with guest execution: optional
// machine implementations are not required to expose their own execution lock,
// and a shallow snapshot must not let a host mutate retained request data.
func (m *Machine) ExternalRequests() []machinecore.ExternalRequest {
	requests, ok := m.machine.(machinecore.ExternalRequestMachine)
	if !ok {
		return nil
	}
	var snapshot []machinecore.ExternalRequest
	_ = m.engine.runMachine(func() error {
		snapshot = append([]machinecore.ExternalRequest(nil), requests.ExternalRequests()...)
		for index := range snapshot {
			snapshot[index].Data = append([]byte(nil), snapshot[index].Data...)
		}
		return nil
	}, applyNone)
	return snapshot
}

// ClearExternalRequests acknowledges host actions while serialized with cheat
// operations and guest execution. Otherwise a frontend acknowledgement could
// race a frame that appends another request to the same outbox.
func (m *Machine) ClearExternalRequests(through uint64) {
	requests, ok := m.machine.(machinecore.ExternalRequestMachine)
	if !ok {
		return
	}
	_ = m.engine.runMachine(func() error {
		requests.ClearExternalRequests(through)
		return nil
	}, applyNone)
}

func (m *Machine) SupportsPointer() bool {
	pointer, ok := m.machine.(machinecore.PointerInputMachine)
	return ok && pointer.SupportsPointer()
}

func (m *Machine) QueuePointer(event machinecore.PointerInputEvent) error {
	pointer, ok := m.machine.(machinecore.PointerInputMachine)
	if !ok || !pointer.SupportsPointer() {
		return fmt.Errorf("loaded title does not support pointer input")
	}
	return m.engine.runMachine(func() error { return pointer.QueuePointer(event) }, applyNone)
}

func (m *Machine) Framebuffer() image.Image {
	return m.machine.Framebuffer()
}

func (m *Machine) DrainAudio() machinecore.AudioChunk {
	return m.machine.DrainAudio()
}

func (m *Machine) SaveState(output io.Writer) error {
	return m.engine.runMachine(
		func() error { return m.machine.SaveState(output) },
		applyNone,
	)
}

func (m *Machine) LoadState(input io.Reader) error {
	return m.engine.runMachineAndResetScan(
		func() error { return m.machine.LoadState(input) },
		applyAllEnabled,
	)
}

func (m *Machine) Close() error {
	return m.engine.runMachineAndResetScan(m.machine.Close, applyNone)
}

var _ machinecore.Machine = (*Machine)(nil)
var _ machinecore.PointerInputMachine = (*Machine)(nil)
var _ machinecore.HostEventReceiver = (*Machine)(nil)
var _ machinecore.NetworkTransportMachine = (*Machine)(nil)
var _ machinecore.ExternalRequestMachine = (*Machine)(nil)
