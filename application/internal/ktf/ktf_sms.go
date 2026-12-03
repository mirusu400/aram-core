package ktf

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/mirusu400/aram-core/application/internal/guest"
	machinecore "github.com/mirusu400/aram-core/core"
	shared "github.com/mirusu400/aram-core/runtime"
)

const (
	smsRead = int32(iota + 1)
	smsDeleteRead
	smsSend
	smsClosed
	maxInboxEntries = 255
)

type smsEntry struct {
	index        uint8
	sender, body string
	read         bool
}

// Only the entries can be modified concurrently by a native handset host.
// The reader, its cursor, and Java objects belong to the guest execution thread.
type smsInbox struct {
	mu       sync.Mutex
	entries  []smsEntry
	receipts [][32]byte
}

func (r *Runtime) ReceiveSMSMessage(sender string, payload []byte) error {
	return r.receiveSMS([32]byte{}, sender, payload)
}

func (r *Runtime) ReceiveSMSWithReceipt(receipt [32]byte, sender string, payload []byte) error {
	if receipt == ([32]byte{}) {
		return fmt.Errorf("empty virtual SMS receipt")
	}
	return r.receiveSMS(receipt, sender, payload)
}

func (r *Runtime) receiveSMS(receipt [32]byte, sender string, payload []byte) error {
	if err := machinecore.ValidateSMSMessage(sender, payload); err != nil {
		return err
	}
	inbox := &r.smsInbox
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if receipt != ([32]byte{}) && slices.Contains(inbox.receipts, receipt) {
		return nil
	}
	if len(inbox.entries) >= maxInboxEntries {
		return fmt.Errorf("WIPI SMS inbox is full")
	}
	var used [256]bool
	for _, entry := range inbox.entries {
		used[entry.index] = true
	}
	index := uint8(1)
	for used[index] {
		index++
	}
	inbox.entries = append(inbox.entries, smsEntry{index: index, sender: sender, body: string(payload)})
	if receipt != ([32]byte{}) {
		if len(inbox.receipts) == maxInboxEntries {
			inbox.receipts = slices.Delete(inbox.receipts, 0, 1)
		}
		inbox.receipts = append(inbox.receipts, receipt)
	}
	return nil
}

func (inbox *smsInbox) snapshot() ([]smsEntry, [][32]byte) {
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	return slices.Clone(inbox.entries), slices.Clone(inbox.receipts)
}

func (inbox *smsInbox) restore(entries []smsEntry, receipts [][32]byte) {
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	inbox.entries = slices.Clone(entries)
	inbox.receipts = slices.Clone(receipts)
}

// CopySMSInboxFrom carries the handset's messages into a relaunched Java host.
func (r *Runtime) CopySMSInboxFrom(old *Runtime) {
	r.smsInbox.restore(old.smsInbox.snapshot())
}

// MSFMessageBuffer identifies the nested byte array of a message. An AOT
// adapter with its own primitive array representation must synchronize it.
func (r *Runtime) MSFMessageBuffer(message uint32) uint32 {
	if state := r.lwcComponents[message]; state != nil {
		return state.image
	}
	return 0
}

// WIPI 1.x MSF defines sms://SHORTMESSAGE:<mode> for message sockets.
// SHORTMSG is the corresponding handset teleservice name.
func smsMode(rawURL string) int32 {
	switch strings.ToLower(rawURL) {
	case "sms://shortmessage:read", "sms://shortmsg:read":
		return smsRead
	case "sms://shortmessage:delread", "sms://shortmsg:delread":
		return smsDeleteRead
	case "sms://shortmessage:send", "sms://shortmsg:send":
		return smsSend
	}
	return 0
}

func (r *Runtime) openSMSSocket(urlAddress uint32, rawURL string) (uint32, error) {
	mode := smsMode(rawURL)
	if mode == 0 || (mode != smsSend && r.smsReader != 0) {
		return 0, r.raiseHostJavaException("org/kwis/msf/io/SchemeNotFoundException")
	}
	instance, err := r.NewHostJavaObject("org/kwis/msf/io/Socket")
	if err != nil {
		return 0, err
	}
	state := r.lwcComponent(instance)
	state.text, state.mode = urlAddress, mode
	if mode != smsSend {
		r.smsReader, r.smsCursor = instance, 0
	}
	return instance, nil
}

func (r *Runtime) smsSocketMethod(socket uint32, state *ktfLWCComponent, signature string) (uint32, error) {
	switch signature {
	case "close()V":
		if r.smsReader == socket {
			r.smsReader, r.smsCursor = 0, 0
		}
		state.mode = smsClosed
		return 0, nil
	case "isStream()Z":
		return 0, nil
	}
	if state.mode == smsClosed {
		return 0, r.raiseHostJavaException("java/io/IOException")
	}
	switch signature {
	case "getMessageMaxLength()I":
		return machinecore.MaxSMSPayloadBytes, nil
	case "getMessageCount()I":
		if r.smsReader == socket {
			r.smsInbox.mu.Lock()
			defer r.smsInbox.mu.Unlock()
			return uint32(len(r.smsInbox.entries) - r.smsCursor), nil
		}
		return 0, nil
	case "recv(Lorg/kwis/msf/io/Message;)V":
		if r.smsReader == socket {
			return r.recvSMS(state.mode == smsDeleteRead)
		}
	case "send(Lorg/kwis/msf/io/Message;)V":
		if state.mode == smsSend {
			return r.sendMSFSMS()
		}
	}
	return 0, r.raiseHostJavaException("java/io/IOException")
}

func (r *Runtime) recvSMS(remove bool) (uint32, error) {
	message, err := r.parameter(2)
	if err != nil {
		return 0, err
	}
	if message == 0 {
		return 0, r.raiseHostJavaException("java/lang/NullPointerException")
	}
	inbox := &r.smsInbox
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	if r.smsCursor >= len(inbox.entries) {
		return 0, r.raiseHostJavaException("java/io/IOException")
	}
	entry := inbox.entries[r.smsCursor]
	state := r.lwcComponent(message)
	if state.image == 0 || state.changeAmount < 0 {
		return 0, r.raiseHostJavaException("java/io/IOException")
	}
	length, err := r.javaArrayLength(state.image)
	if err != nil {
		return 0, err
	}
	offset := uint32(state.changeAmount)
	if offset > length || uint32(len(entry.body)) > length-offset {
		return 0, r.raiseHostJavaException("java/io/IOException")
	}
	address, err := r.NewJavaString(entry.sender)
	if err != nil {
		return 0, err
	}
	if err := r.writeJavaByteArrayRange(state.image, offset, []byte(entry.body)); err != nil {
		return 0, err
	}
	state.text, state.viewAmount = address, int32(len(entry.body))
	state.activeIndex, state.delay = int32(int8(entry.index)), 0
	if entry.read {
		state.delay = 1
	}
	// No sender-supplied timestamp is available. WIPI specifies a null Date
	// in this case. 0x1002 is the CDMA Wireless Messaging teleservice.
	state.date, state.mode = 0, 0x1002
	r.tracef("sms_inbox_read:msf:size=%d", len(entry.body))
	if remove {
		inbox.entries = slices.Delete(inbox.entries, r.smsCursor, r.smsCursor+1)
	} else {
		r.smsCursor++
	}
	return 0, nil
}

func (r *Runtime) sendMSFSMS() (uint32, error) {
	message, err := r.parameter(2)
	if err != nil {
		return 0, err
	}
	if message == 0 {
		return 0, r.raiseHostJavaException("java/lang/NullPointerException")
	}
	state := r.lwcComponent(message)
	if state.image == 0 || state.viewAmount < 1 || state.viewAmount > machinecore.MaxSMSPayloadBytes || state.changeAmount < 0 {
		return 0, r.raiseHostJavaException("java/io/IOException")
	}
	payload, err := r.readJavaByteArrayRange(state.image, uint32(state.changeAmount), uint32(state.viewAmount))
	address := r.javaStringValue(state.text)
	if err != nil || machinecore.ValidateSMSMessage(address, payload) != nil {
		return 0, r.raiseHostJavaException("java/io/IOException")
	}
	return 0, r.queueSMS(address, payload)
}

func (r *Runtime) queueSMS(address string, payload []byte) error {
	if r.SMSOutbox != nil {
		return r.SMSOutbox(address, payload)
	}
	_, err := r.Services.Device.Request(r.ServiceOwner, shared.RequestSMS, address, payload, r.Services.Clock.Monotonic())
	return err
}

func (r *Runtime) writeSMSState(w *guest.StateWriter, entries []smsEntry) {
	w.U32(r.smsReader)
	w.U8(uint8(r.smsCursor))
	w.U8(uint8(len(entries)))
	for _, msg := range entries {
		w.U8(msg.index)
		if msg.read {
			w.U8(1)
		} else {
			w.U8(0)
		}
		w.String16(msg.sender)
		w.U8(uint8(len(msg.body)))
		w.Write([]byte(msg.body))
	}
}

func readSMSState(d *guest.StateDecoder, meta ktfMetadataSnapshot) ([]smsEntry, uint32, int, error) {
	reader, cursor, count := d.U32(), int(d.U8()), int(d.U8())
	if cursor > count || (reader == 0 && cursor != 0) {
		return nil, 0, 0, d.Fail("invalid KTF SMS reader cursor")
	}
	if reader == smsNativeDelete && cursor != 0 {
		return nil, 0, 0, d.Fail("invalid KTF native SMS delete cursor")
	}
	if reader > smsNativeDelete {
		component, exists := meta.LWCComponents[reader]
		mode := smsMode(meta.JavaStrings[component.Text])
		if !exists || (mode != smsRead && mode != smsDeleteRead) || component.Mode != mode ||
			(mode == smsDeleteRead && cursor != 0) {
			return nil, 0, 0, d.Fail("invalid KTF SMS reader socket")
		}
	}
	var used [256]bool
	entries := make([]smsEntry, 0, count)
	for range count {
		index, read, sender := d.U8(), d.U8(), d.String16()
		body := d.Bytes(int(d.U8()))
		if index == 0 || used[index] || read > 1 || machinecore.ValidateSMSMessage(sender, body) != nil {
			return nil, 0, 0, d.Fail("invalid KTF SMS inbox entry")
		}
		used[index] = true
		entries = append(entries, smsEntry{index: index, sender: sender, body: string(body), read: read != 0})
	}
	return entries, reader, cursor, d.Err
}
