package ktf

import (
	"context"
	"slices"

	machinecore "github.com/mirusu400/aram-core/core"
)

const (
	smsNativeRead = uint32(iota + 1)
	smsNativeMarkRead
	smsNativeDelete
	smsNativeMaxSend = 90
)

// WIPIC_phnInterface uses master table 11. Its open, count, close, read,
// send and maximum-length slots are 1..6. On the W8300 the open veneer
// forwards r0/r1 to the teleservice/command HAL call; the send limit is 90.
// The virtual handset supplies the optional SHORTMSG service.
func ktfWIPICSMSHandler(slot int) ktfHostHandler {
	return func(_ context.Context, r *Runtime) (uint32, error) {
		if slot == 6 {
			return smsNativeMaxSend, nil
		}
		arg, err := r.parameter(0)
		if err != nil {
			return 0, err
		}
		if slot == 1 || slot == 5 {
			if arg == 0 {
				return ktfWIPICErrorInvalid, nil
			}
			service, err := r.readCString(arg, 32)
			if err != nil {
				return 0, err
			}
			if service != "SHORTMSG" {
				return ^uint32(15), nil // M_E_NOTSUP
			}
			if slot == 5 {
				return r.sendWIPICSMS()
			}
			mode, err := r.parameter(1)
			if err != nil {
				return 0, err
			}
			if mode > 2 {
				return ktfWIPICErrorInvalid, nil
			}
			if r.smsReader != 0 {
				return ^uint32(9), nil // M_E_ISCONN
			}
			r.smsInbox.mu.Lock()
			defer r.smsInbox.mu.Unlock()
			if len(r.smsInbox.entries) == 0 {
				return ktfWIPICErrorNoEntry, nil
			}
			r.smsReader, r.smsCursor = smsNativeRead+mode, 0
			return r.smsReader, nil
		}
		if arg == 0 || arg > smsNativeDelete || arg != r.smsReader {
			return ^uint32(1), nil // M_E_BADFD
		}
		switch slot {
		case 2:
			r.smsInbox.mu.Lock()
			defer r.smsInbox.mu.Unlock()
			return uint32(len(r.smsInbox.entries) - r.smsCursor), nil
		case 3:
			r.smsReader, r.smsCursor = 0, 0
			return 0, nil
		default:
			return r.readWIPICSMS()
		}
	}
}

func (r *Runtime) readWIPICSMS() (uint32, error) {
	out, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	if out == 0 {
		return ktfWIPICErrorInvalid, nil
	}
	inbox := &r.smsInbox
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if r.smsCursor >= len(inbox.entries) {
		return ktfWIPICErrorNoEntry, nil
	}
	msg := &inbox.entries[r.smsCursor]
	// Packed MC_SmsData in the WIPI 1.x SMS extension. The seven
	// timestamp bytes remain zero for an undated host-supplied message.
	var data [279]byte
	data[0] = msg.index
	if msg.read {
		data[1] = 1
	}
	copy(data[2:14], msg.sender)
	data[14] = byte(len(msg.sender))
	copy(data[15:271], msg.body)
	data[271] = byte(len(msg.body))
	if err := r.CPU.WriteMemory(out, data[:]); err != nil {
		return ktfWIPICErrorInvalid, nil
	}
	r.tracef("sms_inbox_read:wipic:size=%d", len(msg.body))
	if r.smsReader == smsNativeDelete {
		inbox.entries = slices.Delete(inbox.entries, r.smsCursor, r.smsCursor+1)
	} else {
		if r.smsReader == smsNativeMarkRead {
			msg.read = true
		}
		r.smsCursor++
	}
	return 0, nil
}

func (r *Runtime) sendWIPICSMS() (uint32, error) {
	addr, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	buf, err := r.parameter(2)
	if err != nil {
		return 0, err
	}
	size, err := r.parameter(3)
	if err != nil {
		return 0, err
	}
	if addr == 0 || buf == 0 || size == 0 || size > smsNativeMaxSend {
		return ktfWIPICErrorInvalid, nil
	}
	target, err := r.readCString(addr, machinecore.MaxSMSAddressBytes+1)
	if err != nil {
		return ktfWIPICErrorInvalid, nil
	}
	data := make([]byte, size)
	if err := r.CPU.ReadMemory(buf, data); err != nil || machinecore.ValidateSMSMessage(target, data) != nil {
		return ktfWIPICErrorInvalid, nil
	}
	if err := r.queueSMS(target, data); err != nil {
		return ktfWIPICError, nil
	}
	return 0, nil
}
