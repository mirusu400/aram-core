package application

import (
	"fmt"

	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	"github.com/mirusu400/aram-core/cpu"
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
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return cpu.ErrClosed
	}
	host := m.smsRuntimeLocked()
	if host == nil {
		return fmt.Errorf("loaded runtime has no SMS inbox")
	}
	return host.ReceiveSMSMessage(sender, payload)
}
