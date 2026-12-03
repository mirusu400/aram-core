package ktf

import (
	"fmt"
	"math"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

// Network owns the socket and its unread data. The native interface retains
// only its descriptors, one-shot readiness subscriptions and completion order.
func (r *Runtime) writeWIPICSocketState(w *guest.StateWriter) {
	w.U32(uint32(len(r.wipicSockets)))
	for _, fd := range guest.SortedUint32Keys(r.wipicSockets) {
		s := r.wipicSockets[fd]
		w.U32(fd)
		w.U64(uint64(s.Service))
		w.U32(s.ReadCallback)
		w.U32(s.ReadParameter)
		w.U32(s.WriteCallback)
		w.U32(s.WriteParameter)
	}
	w.U32(uint32(len(r.pendingNetCallbacks)))
	for _, cb := range r.pendingNetCallbacks {
		w.U32(cb.socket)
		w.U32(cb.procedure)
		w.U32(cb.result)
		w.U32(cb.parameter)
	}
}

func readWIPICSocketState(d *guest.StateDecoder, services *shared.Services, owner shared.OwnerID, javaSockets map[uint32]shared.ServiceID) (map[uint32]ktfWIPICSocket, []ktfPendingNetCallback, error) {
	count := d.U32()
	if count > maxKTFStateEntries || count > services.Config.Limits.Network.MaxSockets {
		return nil, nil, d.Fail("KTF native socket quota")
	}
	sockets := make(map[uint32]ktfWIPICSocket, count)
	var previous uint32
	for range count {
		fd := d.U32()
		if fd <= previous {
			return nil, nil, d.Fail("noncanonical KTF native socket descriptor")
		}
		sockets[fd] = ktfWIPICSocket{
			Service:      shared.ServiceID(d.U64()),
			ReadCallback: d.U32(), ReadParameter: d.U32(),
			WriteCallback: d.U32(), WriteParameter: d.U32(),
		}
		previous = fd
	}
	count = d.U32()
	if count > maxKTFStateEntries {
		return nil, nil, d.Fail("KTF network callback quota")
	}
	callbacks := make([]ktfPendingNetCallback, count)
	for i := range callbacks {
		callbacks[i] = ktfPendingNetCallback{
			socket: d.U32(), procedure: d.U32(), result: d.U32(), parameter: d.U32(),
		}
	}
	if d.Err != nil {
		return nil, nil, d.Err
	}
	if err := validateWIPICSocketState(services, owner, javaSockets, sockets, callbacks); err != nil {
		return nil, nil, d.Fail(err.Error())
	}
	return sockets, callbacks, nil
}

func validateWIPICSocketState(services *shared.Services, owner shared.OwnerID, javaSockets map[uint32]shared.ServiceID, sockets map[uint32]ktfWIPICSocket, callbacks []ktfPendingNetCallback) error {
	if len(sockets) > maxKTFStateEntries || len(callbacks) > maxKTFStateEntries {
		return shared.ErrLimitExceeded
	}
	for fd, s := range sockets {
		if fd == 0 || fd > math.MaxInt32 || s.Service.Slot() != fd ||
			s.ReadCallback == 0 && s.ReadParameter != 0 || s.WriteCallback == 0 && s.WriteParameter != 0 {
			return fmt.Errorf("invalid KTF native socket %d", fd)
		}
		if _, err := services.Network.SocketInfo(owner, s.Service); err != nil {
			return fmt.Errorf("invalid KTF native socket %d: %w", fd, err)
		}
	}
	for _, id := range javaSockets {
		if s, exists := sockets[id.Slot()]; exists && s.Service == id {
			return fmt.Errorf("KTF native socket %d is also owned by a Java socket", id)
		}
	}
	for _, cb := range callbacks {
		if _, live := sockets[cb.socket]; cb.procedure == 0 || cb.socket != 0 && !live {
			return fmt.Errorf("invalid KTF network callback for socket %d", cb.socket)
		}
	}
	return nil
}
