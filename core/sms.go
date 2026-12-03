package core

import "fmt"

const (
	MaxSMSAddressBytes = 12
	MaxSMSPayloadBytes = 255
)

// SMSMessageReceiver provides a simulated handset inbox to guests that can
// read message contents. The payload is in the guest's own encoding.
type SMSMessageReceiver interface {
	AcceptsSMSMessage() bool
	ReceiveSMSMessage(sender string, payload []byte) error
}

// VirtualSMSInbox records a receipt atomically with delivery so a retried
// network acknowledgement cannot add a second copy to the handset.
type VirtualSMSInbox interface {
	SMSMessageReceiver
	ReceiveSMSWithReceipt(receipt [32]byte, sender string, payload []byte) error
}

// ReplayPlaybackMachine reports when external network actions must be suppressed.
type ReplayPlaybackMachine interface {
	ReplayPlaybackActive() bool
}

func ValidateSMSMessage(sender string, payload []byte) error {
	if len(sender) == 0 || len(sender) > MaxSMSAddressBytes {
		return fmt.Errorf("SMS address must contain 1..%d digits", MaxSMSAddressBytes)
	}
	for i := range len(sender) {
		if sender[i] < '0' || sender[i] > '9' {
			return fmt.Errorf("SMS address contains a non-digit")
		}
	}
	if len(payload) == 0 || len(payload) > MaxSMSPayloadBytes {
		return fmt.Errorf("SMS payload must contain 1..%d bytes", MaxSMSPayloadBytes)
	}
	return nil
}
