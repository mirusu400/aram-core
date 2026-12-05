package ktf

import (
	"context"
	"encoding/binary"
	"math"
	"math/bits"
	"net/netip"
	"slices"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

var ktfNetworkUnavailable = ^uint32(0)

const ktfSocketWouldBlock = ^uint32(18) // -19, M_E_WOULDBLOCK

type ktfPendingNetCallback struct {
	procedure uint32
	result    uint32
	parameter uint32
	socket    uint32 // zero for the two-argument carrier callback
}
type ktfWIPICSocket struct {
	Service                       shared.ServiceID
	ReadCallback, ReadParameter   uint32
	WriteCallback, WriteParameter uint32
}

func (r *Runtime) queueSocketCallback(callback, fd, result, param uint32) bool {
	if callback == 0 {
		return true
	}
	if len(r.pendingNetCallbacks) >= maxKTFStateEntries {
		return false
	}
	r.pendingNetCallbacks = append(r.pendingNetCallbacks, ktfPendingNetCallback{procedure: callback, socket: fd, result: result, parameter: param})
	return true
}

func ktfWIPICNetConnect(_ context.Context, r *Runtime) (uint32, error) {
	cb, err := r.parameter(0)
	if err != nil {
		return 0, err
	}
	param, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	if cb != 0 && len(r.pendingNetCallbacks) >= maxKTFStateEntries {
		return ktfNetworkUnavailable, nil
	}
	result := ktfNetworkUnavailable
	if r.Services != nil {
		available, err := r.Services.SocketProviderAvailable(r.ServiceOwner)
		if err != nil {
			return 0, err
		}
		if available {
			result = 0
		}
	}
	r.tracef("wipic_net_connect:callback=0x%08x:parameter=0x%08x:result=%d", cb, param, int32(result))
	r.queueSocketCallback(cb, 0, result, param)
	return 0, nil
}

// ktfWIPICNetSocketAccept answers MC_netSocketAccept as the handset does. Its
// provider never touches a socket and keeps no callback (SPH-W8300, network
// table +0x30): it refuses a null callback with -9 and every other call with
// -16. The handset also answers -14 to a program that has no connection up;
// that state is not modelled, so a caller here is taken to be connected.
// Left unhandled, the slot answered 0 and a title waited for a callback
// that the handset never makes either.
func ktfWIPICNetSocketAccept(_ context.Context, r *Runtime) (uint32, error) {
	callback, err := r.parameter(1)
	if err != nil {
		return 0, err
	}
	if callback == 0 {
		return ^uint32(8), nil // -9
	}
	return ^uint32(15), nil // -16
}

func ktfWIPICNetClose(_ context.Context, r *Runtime) (uint32, error) {
	for _, fd := range guest.SortedUint32Keys(r.wipicSockets) {
		s := r.wipicSockets[fd]
		if err := r.Services.Network.CloseSocket(r.ServiceOwner, s.Service, r.Services.Events); err != nil {
			return 0, err
		}
		delete(r.wipicSockets, fd)
	}
	r.pendingNetCallbacks = nil
	r.tracef("wipic_net_close")
	return 0, nil
}

func ktfWIPICNetUtility(slot int) ktfHostHandler {
	return func(_ context.Context, r *Runtime) (uint32, error) {
		value, err := r.parameter(0)
		if err != nil {
			return 0, err
		}
		switch slot {
		case 0, 2:
			return bits.ReverseBytes32(value), nil
		case 1, 3:
			return uint32(bits.ReverseBytes16(uint16(value))), nil
		case 4:
			s, err := r.readCString(value, 64)
			if err != nil {
				return 0, err
			}
			addr, err := netip.ParseAddr(s)
			if err != nil || !addr.Is4() {
				return ktfNetworkUnavailable, nil
			}
			bytes := addr.As4()
			return binary.LittleEndian.Uint32(bytes[:]), nil
		default:
			target, err := r.parameter(1)
			if err != nil {
				return 0, err
			}
			return 0, r.CPU.WriteMemory(target, append([]byte(ktfIPv4(value)), 0))
		}
	}
}

func ktfIPv4(value uint32) string {
	var bytes [4]byte
	binary.LittleEndian.PutUint32(bytes[:], value)
	return netip.AddrFrom4(bytes).String()
}

// Slots 30..32 are the additional KTF billing socket connect/write/read
// entries in Demon Hunter. Connect passes a billing-service label before
// the callback and parameter. Both tables ultimately use the same TCP store.
func ktfWIPICSocketCall(slot int) ktfHostHandler {
	return func(_ context.Context, r *Runtime) (uint32, error) {
		var a [6]uint32
		count := 3
		switch slot {
		case 2:
			count = 2
		case 3:
			count = 5
		case 6:
			count = 1
		case 30:
			count = 6
		}
		for i := range count {
			v, err := r.parameter(uint32(i))
			if err != nil {
				return 0, err
			}
			a[i] = v
		}
		if r.Services == nil {
			return ktfNetworkUnavailable, nil
		}
		fd := a[0]
		sock, exists := r.wipicSockets[fd]
		if slot == 2 {
			if a[0] != 2 || a[1] != 1 || len(r.wipicSockets) >= maxKTFStateEntries {
				return ktfNetworkUnavailable, nil
			}
			id, err := r.Services.Network.OpenSocket(r.ServiceOwner, int32(a[0]), int32(a[1]))
			if err != nil {
				return ktfNetworkUnavailable, nil
			}
			if id.Slot() > math.MaxInt32 {
				_ = r.Services.Network.CloseSocket(r.ServiceOwner, id, r.Services.Events)
				return ktfNetworkUnavailable, nil
			}
			if r.wipicSockets == nil {
				r.wipicSockets = make(map[uint32]ktfWIPICSocket)
			}
			r.wipicSockets[id.Slot()] = ktfWIPICSocket{Service: id}
			return id.Slot(), nil
		}
		if !exists {
			return ktfNetworkUnavailable, nil
		}
		switch slot {
		case 3, 30:
			cb, param := a[count-2], a[count-1]
			if cb != 0 && len(r.pendingNetCallbacks) >= maxKTFStateEntries {
				return ktfNetworkUnavailable, nil
			}
			host, port := ktfIPv4(a[1]), bits.ReverseBytes16(uint16(a[2]))
			success := shared.IsLocalSocketEndpoint(host, port)
			err := r.Services.Network.ConnectSocket(r.ServiceOwner, sock.Service, host, port)
			if err != nil {
				return ktfNetworkUnavailable, nil
			}
			if err := r.Services.CompleteSocketResponse(r.ServiceOwner, sock.Service, success, r.Services.Clock.Monotonic()); err != nil {
				return 0, err
			}
			// Playback can supply the result observed under an older endpoint map.
			info, err := r.Services.Network.SocketInfo(r.ServiceOwner, sock.Service)
			if err != nil {
				return 0, err
			}
			result := ktfNetworkUnavailable
			if info.State == shared.ConnectionConnected {
				result = 0
			}
			r.queueSocketCallback(cb, fd, result, param)
			r.socketReady(fd)
			return 0, nil
		case 4, 31:
			if uint64(a[2]) > r.Services.Config.Limits.Network.MaxBufferBytes {
				return ktfNetworkUnavailable, nil
			}
			data := make([]byte, a[2])
			if err := r.CPU.ReadMemory(a[1], data); err != nil {
				return 0, err
			}
			n, err := r.Services.WriteSocketRequest(r.ServiceOwner, sock.Service, data)
			if err != nil {
				return ktfNetworkUnavailable, nil
			}
			r.socketReady(fd)
			return uint32(n), nil
		case 5, 32:
			info, err := r.Services.Network.SocketInfo(r.ServiceOwner, sock.Service)
			if err != nil || info.State != shared.ConnectionConnected {
				return ktfNetworkUnavailable, nil
			}
			size := min(info.ReadBytes, uint64(a[2]))
			if size == 0 && a[2] != 0 {
				return ktfSocketWouldBlock, nil
			}
			data, err := r.Services.Network.SocketRead(r.ServiceOwner, sock.Service, size)
			if err != nil {
				return ktfNetworkUnavailable, nil
			}
			if err := r.CPU.WriteMemory(a[1], data); err != nil {
				return 0, err
			}
			return uint32(len(data)), nil
		case 6:
			if err := r.Services.Network.CloseSocket(r.ServiceOwner, sock.Service, r.Services.Events); err != nil {
				return ktfNetworkUnavailable, nil
			}
			delete(r.wipicSockets, fd)
			r.pendingNetCallbacks = slices.DeleteFunc(r.pendingNetCallbacks, func(cb ktfPendingNetCallback) bool { return cb.socket == fd })
		case 13, 14:
			if a[1] == 0 {
				a[2] = 0
			}
			if slot == 13 {
				sock.ReadCallback, sock.ReadParameter = a[1], a[2]
			} else {
				sock.WriteCallback, sock.WriteParameter = a[1], a[2]
			}
			r.wipicSockets[fd] = sock
			r.socketReady(fd)
		}
		return 0, nil
	}
}

func (r *Runtime) socketReady(fd uint32) {
	s := r.wipicSockets[fd]
	info, err := r.Services.Network.SocketInfo(r.ServiceOwner, s.Service)
	if err != nil || info.State != shared.ConnectionConnected {
		return
	}
	if s.WriteCallback != 0 && r.queueSocketCallback(s.WriteCallback, fd, 0, s.WriteParameter) {
		s.WriteCallback, s.WriteParameter = 0, 0
	}
	if info.ReadBytes > 0 && s.ReadCallback != 0 && r.queueSocketCallback(s.ReadCallback, fd, 0, s.ReadParameter) {
		s.ReadCallback, s.ReadParameter = 0, 0
	}
	r.wipicSockets[fd] = s
}

// Readiness registrations remain armed while the bounded callback queue is
// full. Refill its newly vacant slot in stable descriptor order after a pop.
func (r *Runtime) retrySocketReadiness() {
	for _, fd := range guest.SortedUint32Keys(r.wipicSockets) {
		r.socketReady(fd)
		if len(r.pendingNetCallbacks) >= maxKTFStateEntries {
			break
		}
	}
}
