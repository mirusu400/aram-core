package brewrt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/cpu"
)

func TestBREWOfflineSocketsAreAllocatedBeforeConnection(t *testing.T) {
	runtime := newSyntheticRuntime(t)
	call := func(base, slot, receiver, arg uint32) uint32 {
		t.Helper()
		for register, value := range map[uint32]uint32{
			cpu.RegisterR0: receiver,
			cpu.RegisterR1: arg,
			cpu.RegisterLR: returnTrap | 1,
		} {
			if err := runtime.cpu.WriteRegister(register, value); err != nil {
				t.Fatal(err)
			}
		}
		handled, _, _, err := runtime.handleAppletMethodTrap(base + slot*2 + 2)
		if err != nil || !handled {
			t.Fatalf("trap base=0x%x slot=%d handled=%v err=%v", base, slot, handled, err)
		}
		result, err := runtime.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := call(netTrapBase, 5, netObject, 0)  // AEE_SOCK_STREAM
	second := call(netTrapBase, 5, netObject, 1) // AEE_SOCK_DGRAM
	if first == 0 || second == 0 || first == second {
		t.Fatalf("OpenSocket returned non-distinct handles 0x%x and 0x%x", first, second)
	}
	for _, object := range []uint32{first, second} {
		var encoded [4]byte
		if err := runtime.cpu.ReadMemory(object, encoded[:]); err != nil {
			t.Fatal(err)
		}
		if got := binary.LittleEndian.Uint32(encoded[:]); got != socketVTable {
			t.Fatalf("socket 0x%x vtable=0x%x, want 0x%x", object, got, socketVTable)
		}
	}
	if got := call(socketTrapBase, 7, first, 0); got != brewNetError {
		t.Fatalf("offline Connect=%d, want AEE_NET_ERROR", got)
	}
	if got := call(socketTrapBase, 6, first, 0); got != brewNetDown {
		t.Fatalf("socket GetLastError=0x%x, want AEE_NET_ENETDOWN", got)
	}
	if got := call(socketTrapBase, 4, first, 0); got != 0 {
		t.Fatalf("socket Cancel=%d, want success", got)
	}
	if got := call(netTrapBase, 5, netObject, 99); got != 0 {
		t.Fatalf("unsupported socket type returned 0x%x, want null", got)
	}
	if got := call(netTrapBase, 4, netObject, 0); got != brewNetSockNotSupported {
		t.Fatalf("INetMgr GetLastError=0x%x, want AEE_NET_ESOCKNOSUPPORT", got)
	}
	runtime.releaseInterfaceObject(first)
	if runtime.socketHandles[first] != nil || runtime.heapAllocated[first] != 0 {
		t.Fatal("released socket remains allocated")
	}
	if runtime.socketHandles[second] == nil {
		t.Fatal("releasing one socket also removed the other")
	}
}

func TestKTFAsyncSendAndSocketReads(t *testing.T) {
	r := newSyntheticRuntime(t)
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 0)
	callKTF := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(slot) }, append([]uint32{ktfServiceObject}, args...)...)
	}
	callSocket := func(slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.handleGuestSocketMethod(slot) }, append([]uint32{socket}, args...)...)
	}
	write := func(addr uint32, data []byte) {
		t.Helper()
		if err := r.cpu.WriteMemory(addr, data); err != nil {
			t.Fatal(err)
		}
	}
	read := func(addr uint32, size int) []byte {
		t.Helper()
		data := make([]byte, size)
		if err := r.cpu.ReadMemory(addr, data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	var writes, polls int
	r.SetSocketExchange(func(host string, port uint16, prior uint64, data []byte, room uint64) ([]byte, error) {
		if host != "mojess.com" || port != 2000 || room > maxBREWSocketBuffer {
			t.Fatalf("unexpected exchange destination or quota %q %d %d", host, port, room)
		}
		if len(data) == 0 {
			polls++
			if prior != 3 {
				t.Fatalf("poll offset %d", prior)
			}
			if polls == 1 {
				return nil, nil
			}
			return []byte("peer"), nil
		}
		writes++
		if writes == 1 && prior == 0 && string(data) == "req" {
			return []byte("reply"), nil
		}
		return nil, errors.New("rejected datagram")
	})
	const result, name, callback, buf = heapBase + 1024, heapBase + 1056, heapBase + 1088, heapBase + 1120
	var encoded [24]byte
	binary.LittleEndian.PutUint32(encoded[16:], 0x12000)
	binary.LittleEndian.PutUint32(encoded[20:], 0x1234)
	write(callback, encoded[:])
	write(name, []byte("test.invalid\x00"))
	persistentGuestCall(t, r, r.lookupVirtualHost, netObject, result, name, callback)
	if len(r.timers) != 0 {
		t.Fatal("unknown host received a virtual address")
	}
	write(name, []byte("MOJESS.COM.\x00"))
	persistentGuestCall(t, r, r.lookupVirtualHost, netObject, result, name, callback)
	if got := read(result, 8); !bytes.Equal(got, []byte{1, 0, 0, 0, 192, 0, 2, 1}) {
		t.Fatalf("DNS result %x", got)
	}
	// The socket is associated after DNS returns in KTF ranking games.
	callKTF(2, netObject, socket)
	callKTF(3, 0x13000, 0x5678, 0)
	if len(r.timers) != 2 || r.timers[0].context != 0x1234 || r.timers[1].context != 0x5678 {
		t.Fatalf("DNS and connect callbacks %+v", r.timers)
	}
	r.timers = nil
	write(stackEntrySP, []byte{0xd0, 0x07})
	if err := r.cpu.WriteRegister(cpu.RegisterSP, stackEntrySP); err != nil {
		t.Fatal(err)
	}
	write(buf, []byte("req"))
	if got := callKTF(5, buf, 3, 0x010200c0); got != 3 || writes != 1 {
		t.Fatalf("send=%d writes=%d", got, writes)
	}
	if len(r.postedEvents) != 1 || r.postedEvents[0].event != 0xff9b || r.postedEvents[0].wParam != 0 {
		t.Fatalf("send completion %+v", r.postedEvents)
	}
	callSocket(2, 0x14000, 0x9abc)
	r.pollKTFSocket()
	if polls != 0 || len(r.timers) != 1 || r.timers[0].context != 0x9abc {
		t.Fatalf("buffered reply readiness %+v polls=%d", r.timers, polls)
	}
	callSocket(4)
	if len(r.timers) != 0 || callSocket(3, buf, 2) != 2 || callSocket(3, buf+2, 64) != 3 || string(read(buf, 5)) != "reply" {
		t.Fatal("cancel removed data or reads lost the packet tail")
	}
	if callSocket(3, buf, 3) != brewNetWait {
		t.Fatal("an empty receive did not report would-block")
	}
	callSocket(2, 0x14000, 0x9abc)
	r.pollKTFSocket()
	r.clock += 100 * time.Millisecond
	r.pollKTFSocket()
	if polls != 1 || len(r.timers) != 0 {
		t.Fatal("empty peer mailbox woke the reader or polled too frequently")
	}
	r.clock += 150 * time.Millisecond
	r.pollKTFSocket()
	if polls != 2 || len(r.timers) != 1 || callSocket(3, buf, 40) != 4 || string(read(buf, 4)) != "peer" {
		t.Fatal("asynchronous peer message was not delivered")
	}
	if got := callKTF(5, buf, 4, 0x010200c0); got != brewNetError || writes != 2 || r.postedEvents[1].wParam == 0 {
		t.Fatal("provider failure did not produce a failed send completion")
	}
	r.releaseInterfaceObject(socket)
	r.clock += time.Second
	r.pollKTFSocket()
	if r.ktfSocket != 0 || len(r.postedEvents) != 0 || len(r.timers) != 0 || polls != 2 {
		t.Fatal("released socket retained network activity")
	}
}

// game-top titles read the carrier socket right after association and arm
// Readable when the handset reports would-block, before they send a request.
func TestKTFReadBeforeFirstDatagramWouldBlock(t *testing.T) {
	r := newSyntheticRuntime(t)
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 1)
	other := persistentGuestCall(t, r, r.openGuestSocket, netObject, 1)
	callSocket := func(object, slot uint32, args ...uint32) uint32 {
		t.Helper()
		return persistentGuestCall(t, r, func() error { return r.handleGuestSocketMethod(slot) }, append([]uint32{object}, args...)...)
	}
	const buf = heapBase + 1120
	// Without the carrier service a read still fails.
	if callSocket(socket, 3, buf, 1) != brewNetError || callSocket(socket, 6) != brewNetDown {
		t.Fatal("offline carrier read did not fail")
	}
	r.SetSocketExchange(func(host string, port uint16, prior uint64, data []byte, room uint64) ([]byte, error) {
		if host != "mojess.com" || port != 2000 || string(data) != "req" {
			t.Fatalf("unexpected exchange %q %d %q", host, port, data)
		}
		return []byte("reply"), nil
	})
	socket = persistentGuestCall(t, r, r.openGuestSocket, netObject, 1)
	persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(2) }, ktfServiceObject, netObject, socket)
	if callSocket(socket, 3, buf, 1) != brewNetWait || callSocket(socket, 6) != 0 {
		t.Fatal("attached carrier socket did not report would-block")
	}
	// A socket that is not attached to the carrier keeps failing.
	if callSocket(other, 3, buf, 1) != brewNetError {
		t.Fatal("unattached socket became readable")
	}
	callSocket(socket, 2, 0x14000, 0x9abc)
	if len(r.timers) != 0 {
		t.Fatalf("reader woke without data %+v", r.timers)
	}
	if err := r.cpu.WriteMemory(stackEntrySP, []byte{0xd0, 0x07}); err != nil {
		t.Fatal(err)
	}
	if err := r.cpu.WriteRegister(cpu.RegisterSP, stackEntrySP); err != nil {
		t.Fatal(err)
	}
	if err := r.cpu.WriteMemory(buf, []byte("req")); err != nil {
		t.Fatal(err)
	}
	if got := persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(5) }, ktfServiceObject, buf, 3, 0x010200c0); got != 3 {
		t.Fatalf("send=%d", got)
	}
	if len(r.timers) != 1 || r.timers[0].context != 0x9abc || callSocket(socket, 3, buf, 16) != 5 {
		t.Fatalf("reply did not wake the reader %+v", r.timers)
	}
}

// 더블드래곤 releases its socket inside the socket's own Readable callback and
// then arms Readable again through the stale pointer.
func TestReleasedSocketIgnoresReadinessRequests(t *testing.T) {
	r := newSyntheticRuntime(t)
	r.SetSocketExchange(func(string, uint16, uint64, []byte, uint64) ([]byte, error) {
		return []byte("reply"), nil
	})
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 1)
	persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(2) }, ktfServiceObject, netObject, socket)
	callSocket := func(object, slot uint32, args ...uint32) error {
		t.Helper()
		for i, value := range append([]uint32{object}, args...) {
			if err := r.cpu.WriteRegister(cpu.RegisterR0+uint32(i), value); err != nil {
				t.Fatal(err)
			}
		}
		return r.handleGuestSocketMethod(slot)
	}
	r.releaseInterfaceObject(socket)
	for _, slot := range []uint32{2, 14, 4} {
		if err := callSocket(socket, slot, 0x14000, 0x9abc); err != nil {
			t.Fatalf("stale slot %d: %v", slot, err)
		}
		if result, _ := r.cpu.ReadRegister(cpu.RegisterR0); result != 0 {
			t.Fatalf("stale slot %d returned 0x%x", slot, result)
		}
	}
	if len(r.timers) != 0 || r.ktfSocket != 0 {
		t.Fatalf("stale socket queued %+v", r.timers)
	}
	// Other calls through the stale pointer, and unknown objects, still fail.
	if callSocket(socket, 3, heapBase+1120, 1) == nil || callSocket(heapBase+1120, 2, 0x14000, 0) == nil {
		t.Fatal("stale read or unknown socket succeeded")
	}
}

func TestKTFReadableRegistrationReplacesQueuedReader(t *testing.T) {
	r := newSyntheticRuntime(t)
	r.SetSocketExchange(func(string, uint16, uint64, []byte, uint64) ([]byte, error) {
		return []byte("reply"), nil
	})
	object := persistentGuestCall(t, r, r.openGuestSocket, netObject, 1)
	r.ktfSocket = object
	register := func(slot, function uint32) {
		t.Helper()
		persistentGuestCall(t, r, func() error { return r.handleGuestSocketMethod(slot) }, object, function, 0)
	}
	register(2, 0x13000) // Reader is waiting when the reply arrives.
	register(14, 0x14000)
	if !r.exchangeDatagram(r.socketHandles[object], "test", 123, []byte("request")) {
		t.Fatal("datagram rejected")
	}
	// Heroes Lore arms its next read in the send path, before callbacks run.
	register(2, 0x15000)
	if len(r.timers) != 2 || r.timers[0].function != 0x14000 || r.timers[1].function != 0x15000 {
		t.Fatalf("expected the writer and the latest reader, got %+v", r.timers)
	}
}

// Gravity's Ragnarok network library polls INetMgr::NetStatus while it waits
// for the first reply and abandons the exchange if the PPP link is closed.
func TestKTFCarrierSessionReportsOpenLink(t *testing.T) {
	r := newSyntheticRuntime(t)
	status := func() uint32 {
		t.Helper()
		if err := r.cpu.WriteRegister(cpu.RegisterLR, returnTrap|1); err != nil {
			t.Fatal(err)
		}
		handled, _, _, err := r.handleAppletMethodTrap(netTrapBase + 6*2 + 2)
		if err != nil || !handled {
			t.Fatalf("INetMgr NetStatus handled=%v err=%v", handled, err)
		}
		got, err := r.cpu.ReadRegister(cpu.RegisterR0)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	socket := persistentGuestCall(t, r, r.openGuestSocket, netObject, 1)
	persistentGuestCall(t, r, func() error { return r.ktfSocketMethod(2) }, ktfServiceObject, netObject, socket)
	if got := status(); got != 4 {
		t.Fatalf("offline KTF socket NetStatus = %d, want NET_PPP_CLOSED", got)
	}
	r.SetSocketExchange(func(string, uint16, uint64, []byte, uint64) ([]byte, error) { return nil, nil })
	if got := status(); got != 2 {
		t.Fatalf("modeled carrier NetStatus = %d, want NET_PPP_OPEN", got)
	}
	r.releaseInterfaceObject(socket)
	if got := status(); got != 4 {
		t.Fatalf("released KTF socket NetStatus = %d, want NET_PPP_CLOSED", got)
	}
}
