package ktf

import (
	"bytes"
	"encoding/binary"
	"maps"
	"slices"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

func TestKTFWIPICSocketStateRoundTrip(t *testing.T) {
	r := newTestRuntime(t)
	write := func() []byte {
		t.Helper()
		var buf bytes.Buffer
		check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&buf)))
		return buf.Bytes()
	}
	restore := func(data []byte) {
		t.Helper()
		decoder := guest.StateDecoder{Reader: bytes.NewReader(data)}
		saved, err := ParseState(r, &decoder)
		check(t, err)
		started := false
		check(t, RestoreState(r, r.CPU, saved, &started))
	}
	legacy := write()
	if schema := binary.LittleEndian.Uint32(legacy[4:8]); schema != ktfStateSchemaV19 {
		t.Fatalf("unused sockets changed legacy version to %d", schema)
	}
	n, owner := r.Services.Network, r.ServiceOwner
	old, err := n.OpenSocket(owner, 2, 1)
	check(t, err)
	check(t, n.CloseSocket(owner, old, r.Services.Events))
	id, err := n.OpenSocket(owner, 2, 1)
	check(t, err)
	if id.Slot() != old.Slot() || id.Generation() == old.Generation() {
		t.Fatal("test needs a recycled socket slot")
	}
	second, err := n.OpenSocket(owner, 2, 1)
	check(t, err)
	check(t, n.ConnectSocket(owner, id, "127.0.0.1", 1234))
	check(t, n.CompleteSocketConnect(owner, id, true, 0, r.Services.Events))
	payload := []byte{0, 1, 0xff}
	check(t, n.InjectSocketRead(owner, id, payload, 0, r.Services.Events))

	sockets := map[uint32]ktfWIPICSocket{
		second.Slot(): {Service: second, WriteCallback: ImageBase | 1, WriteParameter: 201},
		id.Slot():     {Service: id, ReadCallback: ImageBase | 1, ReadParameter: 101},
	}
	callbacks := []ktfPendingNetCallback{
		{procedure: ImageBase | 1, result: 0xffffffff, parameter: 7},
		{socket: second.Slot(), procedure: ImageBase | 1, result: 2, parameter: 19},
	}
	r.wipicSockets, r.pendingNetCallbacks = maps.Clone(sockets), slices.Clone(callbacks)
	data := write()
	if schema := binary.LittleEndian.Uint32(data[4:8]); schema != ktfStateSchemaV22 {
		t.Fatalf("schema %d", schema)
	}
	if !bytes.Equal(data, write()) {
		t.Fatal("identical socket states did not serialize identically")
	}
	delete(r.wipicSockets, id.Slot())
	r.pendingNetCallbacks = nil
	restore(data)
	if !maps.Equal(sockets, r.wipicSockets) || !slices.Equal(callbacks, r.pendingNetCallbacks) {
		t.Fatal("restoring lost the descriptor generation, subscriptions or completion order")
	}
	read, err := r.Services.Network.SocketRead(owner, r.wipicSockets[id.Slot()].Service, 3)
	if err != nil || !bytes.Equal(read, payload) {
		t.Fatalf("unread socket bytes after restore: %x, %v", read, err)
	}
	restore(legacy)
	if len(r.wipicSockets) != 0 || len(r.pendingNetCallbacks) != 0 {
		t.Fatal("loading a pre-socket state retained live descriptors or callbacks")
	}
}

func TestKTFWIPICSocketStateRejectsMalformedReferences(t *testing.T) {
	r := newTestRuntime(t)
	id, err := r.Services.Network.OpenSocket(r.ServiceOwner, 2, 1)
	check(t, err)
	fd := id.Slot()
	r.wipicSockets = map[uint32]ktfWIPICSocket{fd: {Service: id}}
	r.pendingNetCallbacks = []ktfPendingNetCallback{{socket: fd, procedure: ImageBase | 1}}
	var buf bytes.Buffer
	r.writeWIPICSocketState(guest.NewStateWriter(&buf))
	for _, tc := range []struct {
		name   string
		offset int
		value  uint32
	}{
		{"socket quota", 0, maxKTFStateEntries + 1},
		{"zero descriptor", 4, 0},
		{"generation", 12, id.Generation() + 1},
		{"disarmed read parameter", 20, 1},
		{"disarmed write parameter", 28, 1},
		{"callback quota", 32, maxKTFStateEntries + 1},
		{"callback to closed descriptor", 36, fd + 500},
		{"null callback", 40, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Clone(buf.Bytes())
			binary.LittleEndian.PutUint32(data[tc.offset:], tc.value)
			d := guest.StateDecoder{Reader: bytes.NewReader(data)}
			if _, _, err := readWIPICSocketState(&d, r.Services, r.ServiceOwner, nil); err == nil {
				t.Fatal("accepted malformed socket state")
			}
		})
	}
	for _, tc := range []struct {
		owner shared.OwnerID
		java  map[uint32]shared.ServiceID
	}{
		{r.ServiceOwner + 1, nil}, {r.ServiceOwner, map[uint32]shared.ServiceID{5: id}},
	} {
		d := guest.StateDecoder{Reader: bytes.NewReader(buf.Bytes())}
		if _, _, err := readWIPICSocketState(&d, r.Services, tc.owner, tc.java); err == nil {
			t.Fatal("accepted another socket owner's descriptor")
		}
	}
}

func TestKTFWIPICSocketCallbackParametersSurviveGC(t *testing.T) {
	r := newTestRuntime(t)
	// The heap base itself is a conservative root.
	_, err := r.AllocateWords(2)
	check(t, err)
	armed, err := r.AllocateWords(2)
	check(t, err)
	queued, err := r.AllocateWords(2)
	check(t, err)
	r.wipicSockets = map[uint32]ktfWIPICSocket{1: {ReadCallback: ImageBase | 1, ReadParameter: armed}}
	r.pendingNetCallbacks = []ktfPendingNetCallback{{procedure: ImageBase | 1, parameter: queued}}
	r.collectJavaHeap()
	allocations := r.Heap.Root().Allocations
	if allocations[armed] == 0 || allocations[queued] == 0 {
		t.Fatal("GC released a callback parameter before dispatch")
	}
	r.wipicSockets = nil
	r.pendingNetCallbacks = nil
	r.collectJavaHeap()
	if allocations[armed] != 0 || allocations[queued] != 0 {
		t.Fatal("GC retained a released callback parameter")
	}
}
