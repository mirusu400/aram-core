package brewrt

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// A datagram for a host no service answers is accepted like any other. The
// failure arrives as an AEE_NET_ERROR completion and in later reads, because
// some libraries report an immediate failure through a synchronous
// ISHELL_SendEvent and then reuse the socket that the applet released.
func TestKTFSendToUnservedHostFailsThroughCompletion(t *testing.T) {
	r := newSyntheticRuntime(t)
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 0)
	r.SetSocketExchange(func(host string, port uint16, prior uint64, data []byte, room uint64) ([]byte, error) {
		t.Fatalf("exchange with unserved host %q:%d", host, port)
		return nil, nil
	})
	callKTF := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(slot) }, append([]uint32{ktfServiceObject}, args...)...)
	}
	callSocket := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.handleGuestSocketMethod(slot) }, append([]uint32{socket}, args...)...)
	}
	callKTF(2, netObject, socket)
	if err := r.cpu.WriteMemory(stackEntrySP, []byte{0x50, 0xc3}); err != nil {
		t.Fatal(err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterSP, stackEntrySP); err != nil {
		t.Fatal(err)
	}
	const buf = heapBase + 1120
	if err := r.cpu.WriteMemory(buf, []byte("PH\x00\x08")); err != nil {
		t.Fatal(err)
	}
	// 10.0.0.1 is not a virtual service address.
	if got := callKTF(5, buf, 4, 0x0100000a); got != 4 {
		t.Fatalf("send = 0x%08x, want 4", got)
	}
	if len(r.postedEvents) != 1 || r.postedEvents[0].event != ktfSendComplete || r.postedEvents[0].wParam != brewNetError {
		t.Fatalf("send completion %+v, want AEE_NET_ERROR", r.postedEvents)
	}
	callSocket(socketReadableSlot, 0x14000, 0x9abc)
	if len(r.timers) != 1 || r.timers[0].context != 0x9abc {
		t.Fatalf("reader of a failed exchange was not woken: %+v", r.timers)
	}
	if got := callSocket(3, buf, 4); got != brewNetError {
		t.Fatalf("read = 0x%08x, want AEE_NET_ERROR", got)
	}
	if got := callKTF(5, buf, 0, 0x0100000a); got != brewNetError {
		t.Fatalf("empty send = 0x%08x, want AEE_NET_ERROR", got)
	}
}

// A reader armed before the datagram observes the failure: the carrier wakes
// it when it accepts a datagram that no service will answer, and its Read
// reports AEE_NET_ERROR instead of waiting for a reply that never comes.
func TestKTFSendToUnservedHostWakesArmedReader(t *testing.T) {
	r := newSyntheticRuntime(t)
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 0)
	r.SetSocketExchange(func(host string, port uint16, prior uint64, data []byte, room uint64) ([]byte, error) {
		t.Fatalf("exchange with unserved host %q:%d", host, port)
		return nil, nil
	})
	callKTF := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(slot) }, append([]uint32{ktfServiceObject}, args...)...)
	}
	callSocket := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.handleGuestSocketMethod(slot) }, append([]uint32{socket}, args...)...)
	}
	callKTF(2, netObject, socket)
	const buf = heapBase + 1120
	if got := callSocket(3, buf, 4); got != brewNetWait {
		t.Fatalf("read before the first datagram = 0x%08x, want AEE_NET_WOULDBLOCK", got)
	}
	callSocket(socketReadableSlot, 0x14000, 0x9abc)
	if len(r.timers) != 0 {
		t.Fatalf("idle reader woken before any datagram: %+v", r.timers)
	}
	if err := r.cpu.WriteMemory(stackEntrySP, []byte{0x50, 0xc3}); err != nil {
		t.Fatal(err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterSP, stackEntrySP); err != nil {
		t.Fatal(err)
	}
	if err := r.cpu.WriteMemory(buf, []byte("PH\x00\x08")); err != nil {
		t.Fatal(err)
	}
	if got := callKTF(5, buf, 4, 0x0100000a); got != 4 {
		t.Fatalf("send = 0x%08x, want 4", got)
	}
	if len(r.timers) != 1 || r.timers[0].context != 0x9abc || r.timers[0].readinessSlot != socketReadableSlot {
		t.Fatalf("reader armed before the send was not woken: %+v", r.timers)
	}
	if got := callSocket(3, buf, 4); got != brewNetError {
		t.Fatalf("read = 0x%08x, want AEE_NET_ERROR", got)
	}
}

// Once the carrier has reported an AEE_NET_ERROR send completion, it refuses
// further datagrams to unserved hosts on that association until the socket is
// attached again. Datagrams sent before the completion are still accepted.
func TestKTFAssociationRefusesSendsAfterErrorCompletion(t *testing.T) {
	module := make([]byte, 28)
	for index, word := range []uint32{
		0xe59f4010, 0xe5841000, 0xe5842004, 0xe5843008, // ldr r4, =outputAddr; store r1-r3
		0xe3a00001, 0xe12fff1e, outputAddr, // return TRUE
	} {
		binary.LittleEndian.PutUint32(module[index*4:], word)
	}
	r, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 0)
	const applet = heapBase + 0x3000
	r.appletObject = applet
	r.activeClassID = 0x0101e500
	var encoded [12]byte
	binary.LittleEndian.PutUint32(encoded[0:4], applet+0x20)
	if err := r.cpu.WriteMemory(applet, encoded[0:4]); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(encoded[8:12], moduleBase)
	if err := r.cpu.WriteMemory(applet+0x20, encoded[:]); err != nil {
		t.Fatal(err)
	}
	r.SetSocketExchange(func(host string, port uint16, prior uint64, data []byte, room uint64) ([]byte, error) {
		t.Fatalf("exchange with unserved host %q:%d", host, port)
		return nil, nil
	})
	callKTF := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(slot) }, append([]uint32{ktfServiceObject}, args...)...)
	}
	const buf = heapBase + 0x2000
	send := func() uint32 {
		t.Helper()
		if err := r.cpu.WriteMemory(stackEntrySP, []byte{0x50, 0xc3}); err != nil {
			t.Fatal(err)
		}
		if err := r.cpu.WriteRegister(cpu.RegisterSP, stackEntrySP); err != nil {
			t.Fatal(err)
		}
		if err := r.cpu.WriteMemory(buf, []byte("PH\x00\x08")); err != nil {
			t.Fatal(err)
		}
		return callKTF(5, buf, 4, 0x0100000a)
	}
	callKTF(2, netObject, socket)
	if got := send(); got != 4 {
		t.Fatalf("first send = 0x%08x, want 4", got)
	}
	if got := send(); got != 4 {
		t.Fatalf("send before the completion = 0x%08x, want 4", got)
	}
	if err := r.RunCallbacks(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	result := make([]byte, 8)
	if err := r.cpu.ReadMemory(outputAddr, result); err != nil {
		t.Fatal(err)
	}
	if event, wParam := binary.LittleEndian.Uint32(result[0:4]), binary.LittleEndian.Uint32(result[4:8]); event != ktfSendComplete || wParam != brewNetError {
		t.Fatalf("completion event 0x%x wParam 0x%x, want 0x%x AEE_NET_ERROR", event, wParam, ktfSendComplete)
	}
	if got := send(); got != brewNetError {
		t.Fatalf("send after the error completion = 0x%08x, want AEE_NET_ERROR", got)
	}
	callKTF(2, netObject, socket)
	if got := send(); got != 4 {
		t.Fatalf("send after attaching again = 0x%08x, want 4", got)
	}
}
