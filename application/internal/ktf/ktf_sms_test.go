package ktf

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

func TestMSFSMSReadDeleteAndRestore(t *testing.T) {
	r := newTestRuntime(t)
	param := allocWords(t, r, 4)
	call := func(socket uint32, method, sig string, args ...uint32) (uint32, error) {
		t.Helper()
		r.NativeParameterBase = param
		defer func() { r.NativeParameterBase = 0 }()
		check(t, r.writeWords(param, append([]uint32{socket}, args...)))
		return r.handleMSFSocketMethod(method, sig)
	}
	open := func(mode string) uint32 {
		t.Helper()
		value, err := r.newOfflineMSFSocket(newJavaString(t, r, "sms://SHORTMESSAGE:"+mode))
		check(t, err)
		return value
	}
	count := func(socket uint32, expected uint32) {
		t.Helper()
		n, err := call(socket, "getMessageCount", "()I")
		if err != nil || n != expected {
			t.Fatalf("SMS count = %d, %v; want %d", n, err, expected)
		}
	}
	data := []byte{0xbe, 0xc8, 0}
	check(t, r.ReceiveSMSMessage("01012345678", data))
	data[0] = 0
	read := open("read")
	message := newHostObject(t, r, "org/kwis/msf/io/Message")
	state := r.lwcComponent(message)
	var err error
	state.image, err = r.newJavaByteArray(make([]byte, 2))
	check(t, err)
	const recv = "(Lorg/kwis/msf/io/Message;)V"
	if _, err := call(read, "recv", recv, message); err == nil {
		t.Fatal("undersized receive buffer accepted")
	}
	count(read, 1)
	state.image, err = r.newJavaByteArray(make([]byte, 4))
	check(t, err)
	state.changeAmount = 1
	_, err = call(read, "recv", recv, message)
	check(t, err)
	got, err := r.readJavaByteArray(state.image)
	check(t, err)
	if !bytes.Equal(got, []byte{0, 0xbe, 0xc8, 0}) || r.javaStringValue(state.text) != "01012345678" ||
		state.viewAmount != 3 || state.activeIndex != 1 {
		t.Fatalf("received %x, addr %q, length %d, index %d", got, r.javaStringValue(state.text), state.viewAmount, state.activeIndex)
	}
	check(t, r.ReceiveSMSMessage("02", []byte("b")))
	count(read, 1)
	var buffer bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&buffer)))
	check(t, r.ReceiveSMSMessage("03", []byte("c")))
	saved, err := ParseState(r, &guest.StateDecoder{Reader: bytes.NewReader(buffer.Bytes())})
	check(t, err)
	started := false
	check(t, RestoreState(r, r.CPU, saved, &started))
	count(read, 1)
	_, err = call(read, "close", "()V")
	check(t, err)
	del := open("delread")
	count(del, 2)
	_, err = call(del, "recv", recv, message)
	check(t, err)
	_, err = call(del, "close", "()V")
	check(t, err)
	count(open("read"), 1)
	if _, err := call(del, "recv", recv, message); err == nil {
		t.Fatal("closed read socket replayed a deleted message")
	}
}

func TestMSFSMSLegacyStateAndLimits(t *testing.T) {
	r := newTestRuntime(t)
	var buffer bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&buffer)))
	// Schema 17 ends immediately before the empty inbox trailer.
	old := buffer.Bytes()[:buffer.Len()-6]
	binary.LittleEndian.PutUint32(old[4:8], 17)
	saved, err := ParseState(r, &guest.StateDecoder{Reader: bytes.NewReader(old)})
	check(t, err)
	if saved.smsReader != 0 || len(saved.smsEntries) != 0 {
		t.Fatal("legacy snapshot restored a populated inbox")
	}
	if r.ReceiveSMSMessage("1x", []byte("m")) == nil || r.ReceiveSMSMessage("1", make([]byte, 256)) == nil {
		t.Fatal("accepted malformed SMS")
	}
	for range maxInboxEntries {
		check(t, r.ReceiveSMSMessage("1", []byte("m")))
	}
	if r.ReceiveSMSMessage("2", []byte("m")) == nil {
		t.Fatal("full inbox accepted another message")
	}
}

func TestVirtualSMSReceiptSurvivesGuestDeletionAndRelaunch(t *testing.T) {
	r := newTestRuntime(t)
	id := [32]byte{1}
	check(t, r.ReceiveSMSWithReceipt(id, "123", []byte("m")))
	// Deleting a guest entry leaves its network receipt on the handset.
	r.smsInbox.entries = nil
	relaunched := newTestRuntime(t)
	relaunched.CopySMSInboxFrom(r)
	check(t, relaunched.ReceiveSMSWithReceipt(id, "123", []byte("m")))
	entries, receipts := relaunched.smsInbox.snapshot()
	if len(entries) != 0 || len(receipts) != 1 {
		t.Fatalf("retry after deletion produced %d messages, %d receipts", len(entries), len(receipts))
	}
	var state bytes.Buffer
	check(t, WriteState(relaunched, relaunched.CPU, true, guest.NewStateWriter(&state)))
	bad := bytes.Clone(state.Bytes())
	clear(bad[len(bad)-32:])
	if _, err := ParseState(r, &guest.StateDecoder{Reader: bytes.NewReader(bad)}); err == nil {
		t.Fatal("accepted an all-zero receipt in a state")
	}
}

func TestWIPICPhoneSMSInterface(t *testing.T) {
	r := newTestRuntime(t)
	service := writeKTFTestCString(t, r, "SHORTMSG")
	call := func(slot int, args ...uint32) uint32 {
		t.Helper()
		setKTFWIPICCallArguments(t, r, args)
		result, err := ktfWIPICHandler(11, slot)(context.Background(), r)
		check(t, err)
		return result
	}
	if call(1, service, 1) != ktfWIPICErrorNoEntry {
		t.Fatal("empty native inbox opened")
	}
	check(t, r.ReceiveSMSMessage("01042", []byte{0xc7, 0xd1}))
	reader := call(1, service, 1)
	if call(2, reader) != 1 || call(4, reader, 0) != ktfWIPICErrorInvalid || call(2, reader) != 1 {
		t.Fatal("native reader lost the message on an invalid buffer")
	}
	out := heapAlloc(t, r, 279, true)
	if call(4, reader, out) != 0 || call(2, reader) != 0 || call(3, reader) != 0 {
		t.Fatal("native mark-read sequence failed")
	}
	data := make([]byte, 279)
	check(t, r.CPU.ReadMemory(out, data))
	if data[0] != 1 || data[1] != 0 || string(data[2:7]) != "01042" || data[14] != 5 ||
		!bytes.Equal(data[15:17], []byte{0xc7, 0xd1}) || data[271] != 2 {
		t.Fatal("native MC_SmsData layout")
	}
	reader = call(1, service, 2)
	var buf bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&buf)))
	saved, err := ParseState(r, &guest.StateDecoder{Reader: bytes.NewReader(buf.Bytes())})
	check(t, err)
	started := false
	check(t, RestoreState(r, r.CPU, saved, &started))
	if call(4, reader, out) != 0 || call(2, reader) != 0 {
		t.Fatal("restored native delete reader failed")
	}
	check(t, r.CPU.ReadMemory(out, data))
	entries, _ := r.smsInbox.snapshot()
	if data[1] != 1 || len(entries) != 0 {
		t.Fatal("mark-read flag or delete operation lost")
	}
	if call(6) != 90 || call(5, service, writeKTFTestCString(t, r, "01042"), out+15, 2) != 0 {
		t.Fatal("native send failed")
	}
	requests := r.Services.Device.Requests()
	if len(requests) != 1 || requests[0].Target != "01042" || !bytes.Equal(requests[0].Data, []byte{0xc7, 0xd1}) {
		t.Fatal("native SMS outbox")
	}
}
