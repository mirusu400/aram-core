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

func (m *Machine) ReceiveSMSWithReceipt(receipt [32]byte, sender string, payload []byte) error {
	receiver, ok := m.machine.(machinecore.VirtualSMSInbox)
	if !ok {
		return fmt.Errorf("loaded title has no virtual SMS inbox")
	}
	return m.engine.runMachine(func() error {
		return receiver.ReceiveSMSWithReceipt(receipt, sender, payload)
	}, applyNone)
}

func (m *Machine) ReplayPlaybackActive() bool {
	source, ok := m.machine.(machinecore.ReplayPlaybackMachine)
	return ok && source.ReplayPlaybackActive()
}
