package ktf

import (
	"bytes"
	"context"
	"testing"

	shared "github.com/mirusu400/aram-core/runtime"
)

func TestWIPICTCPMasterSlots(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		connect, write, read int
	}{
		{"public", 3, 4, 5}, {"KTF billing", 30, 31, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRuntime(t)
			call := func(table, slot int, args ...uint32) uint32 {
				t.Helper()
				setKTFWIPICCallArguments(t, r, args)
				v, err := ktfWIPICHandler(table, slot)(context.Background(), r)
				check(t, err)
				return v
			}
			p := heapAlloc(t, r, 128, true)
			check(t, r.CPU.WriteMemory(p, []byte("222.237.78.175\x00")))
			ip, port := call(0, 4, p), call(0, 1, 10020)
			if ip != 0xaf4eedde || port != 0x2427 {
				t.Fatalf("network-order endpoint %08x:%x", ip, port)
			}
			fd := call(10, 2, 2, 1)
			connect := []uint32{fd, ip, port}
			if tc.connect == 30 {
				connect = append(connect, p)
			}
			const cb = ImageBase | 1
			connect = append(connect, cb, 0x1234)
			if got := call(10, tc.connect, connect...); got != 0 {
				t.Fatalf("connect = %x", got)
			}
			if len(r.pendingNetCallbacks) != 1 || r.pendingNetCallbacks[0] != (ktfPendingNetCallback{procedure: cb, socket: fd, parameter: 0x1234}) {
				t.Fatalf("connect callback %+v", r.pendingNetCallbacks)
			}
			if got := call(10, tc.read, fd, p, 2); got != ktfSocketWouldBlock {
				t.Fatalf("empty read = %x", got)
			}
			call(10, 13, fd, cb, 0x5678)
			payload := []byte("CKN_C|0|demon|0|00635C002")
			check(t, r.CPU.WriteMemory(p, payload))
			if got := call(10, tc.write, fd, p, uint32(len(payload))); got != uint32(len(payload)) {
				t.Fatalf("write = %x", got)
			}
			if len(r.pendingNetCallbacks) != 2 || r.pendingNetCallbacks[1] != (ktfPendingNetCallback{procedure: cb, socket: fd, parameter: 0x5678}) {
				t.Fatalf("read-ready callback %+v", r.pendingNetCallbacks)
			}
			want := []byte("\x00\x0dSKN_C|0|9999|")
			if n := call(10, tc.read, fd, p, 128); n != uint32(len(want)) {
				t.Fatalf("response size %d", n)
			}
			got := make([]byte, len(want))
			check(t, r.CPU.ReadMemory(p, got))
			if !bytes.Equal(got, want) {
				t.Fatalf("response %q", got)
			}
			if v := call(10, 6, fd); v != 0 || len(r.pendingNetCallbacks) != 0 || len(r.wipicSockets) != 0 {
				t.Fatal("closed descriptor retained callbacks")
			}
			fd = call(10, 2, 2, 1)
			connect[0] = fd
			connect[1] = 0x0100007f // unsupported loopback endpoint
			call(10, tc.connect, connect...)
			if len(r.pendingNetCallbacks) != 1 || r.pendingNetCallbacks[0].result != ktfNetworkUnavailable {
				t.Fatal("unmodeled server connected")
			}
		})
	}
}

func TestWIPICNetConnectReplaysVirtualCarrierWithoutProvider(t *testing.T) {
	r := newTestRuntime(t)
	check(t, r.Services.Replay.SetMode(shared.ReplayRecord))
	r.Services.SocketExchange = func(string, uint16, uint64, []byte, uint64) ([]byte, error) {
		t.Fatal("carrier callback performed a socket exchange")
		return nil, nil
	}
	setKTFWIPICCallArguments(t, r, []uint32{ImageBase | 1, 0})
	_, err := ktfWIPICNetConnect(context.Background(), r)
	check(t, err)
	saved, err := r.Services.MarshalBinary()
	check(t, err)
	replay := newTestRuntime(t)
	check(t, replay.Services.UnmarshalBinary(saved))
	record := replay.Services.Replay.Snapshot()
	if len(record.Entries) != 1 || len(r.pendingNetCallbacks) != 1 || r.pendingNetCallbacks[0].result != 0 {
		t.Fatal("carrier availability was not recorded")
	}
	record.Mode = shared.ReplayPlayback
	record.Cursor = 0
	check(t, replay.Services.Replay.Restore(record))
	setKTFWIPICCallArguments(t, replay, []uint32{ImageBase | 1, 0})
	_, err = ktfWIPICNetConnect(context.Background(), replay)
	check(t, err)
	if len(replay.pendingNetCallbacks) != 1 || replay.pendingNetCallbacks[0].result != 0 || replay.Services.Replay.Snapshot().Cursor != 1 {
		t.Fatal("offline playback diverged from the connected carrier")
	}
}
