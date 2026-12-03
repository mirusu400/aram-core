package application

import (
	"fmt"

	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
)

func (m *Machine) AcceptsSMSMessage() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && m.smsRuntimeLocked() != nil
}

func (m *Machine) smsRuntimeLocked() *ktfrt.Runtime {
	if m.raptor != nil {
		return m.raptor.SMSHost.Load()
	}
	return m.ktf
}

func (m *Machine) ReceiveSMSMessage(sender string, payload []byte) error {
	return m.receiveSMS(nil, sender, payload)
}

func (m *Machine) ReceiveSMSWithReceipt(receipt [32]byte, sender string, payload []byte) error {
	return m.receiveSMS(&receipt, sender, payload)
}

func (m *Machine) receiveSMS(receipt *[32]byte, sender string, payload []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	host := m.smsRuntimeLocked()
	if host == nil {
		return fmt.Errorf("loaded runtime has no SMS inbox")
	}
	if receipt != nil {
		return host.ReceiveSMSWithReceipt(*receipt, sender, payload)
	}
	return host.ReceiveSMSMessage(sender, payload)
}

func (m *Machine) ReplayPlaybackActive() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.guestServicesLocked()
	if s != nil && s.Replay.Mode() == shared.ReplayPlayback {
		return true
	}
	host := m.smsRuntimeLocked()
	return host != nil && host.Services != nil && host.Services.Replay.Mode() == shared.ReplayPlayback
}
