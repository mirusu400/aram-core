package cheat

import (
	"fmt"

	machinecore "github.com/mirusu400/aram-core/core"
)

func (m *Machine) AcceptsSMSMessage() bool {
	receiver, ok := m.machine.(machinecore.SMSMessageReceiver)
	return ok && receiver.AcceptsSMSMessage()
}

func (m *Machine) ReceiveSMSMessage(sender string, payload []byte) error {
	receiver, ok := m.machine.(machinecore.SMSMessageReceiver)
	if !ok {
		return fmt.Errorf("loaded title has no SMS inbox")
	}
	return m.engine.runMachine(func() error {
		return receiver.ReceiveSMSMessage(sender, payload)
	}, applyNone)
}
