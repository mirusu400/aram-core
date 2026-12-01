package application

import (
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/loader/gnex"
)

// AcceptsSMSNotification reports whether the running image installed the
// Mobile C callback. An absent callback silently drops events at the ABI.
func (m *gnex32Machine) AcceptsSMSNotification() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == machinecore.StateRunning && !m.closed &&
		m.runtime != nil && m.runtime.EventAvailable(gnex.GNEX32EventSMSReceive)
}
