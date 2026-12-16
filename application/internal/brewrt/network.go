package brewrt

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
	"github.com/mirusu400/aram-networkd/protocol"
)

const (
	brewNetError            = ^uint32(0) // AEE_NET_ERROR
	brewNetWait             = ^uint32(1) // AEE_NET_WOULDBLOCK
	brewNetSockNotSupported = uint32(0x207)
	brewNetDown             = uint32(0x216)
	brewNetNoMemory         = uint32(0x21f)
	brewNetNotifyStates     = uint32(0x000f) // OPENED, CLOSED, IDLE, ASLEEP
	ktfSendComplete         = 0xff9b
	maxBREWSocketBuffer     = 64 << 10
	socketReadableSlot      = 2
	socketWriteableSlot     = 14
)

// A BREW socket exists independently of a network connection. In particular,
// INetMgr::OpenSocket can succeed while the handset is offline; a later socket
// operation reports the network failure.
type brewSocket struct {
	kind      uint32
	lastError uint32
	closed    bool
	host      string
	port      uint16
	written   uint64
	incoming  []byte
	readable  brewCallback
	nextPoll  time.Duration
	// failedSend records that the carrier has reported an AEE_NET_ERROR send
	// completion on this association. It then refuses further datagrams to
	// unserved hosts until the socket is attached again.
	failedSend bool
}

// SetSocketExchange attaches the host's modeled carrier service. The handset
// neither resolves DNS nor opens sockets on the host network.
func (r *Runtime) SetSocketExchange(exchange shared.SocketExchange) {
	r.socketExchange = exchange
}

func (r *Runtime) openGuestSocket() error {
	kind, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return fmt.Errorf("read BREW socket type: %w", err)
	}
	// BREW defines STREAM, DGRAM, and (in later versions) UNSPEC.
	if kind > 2 {
		r.netLastError = brewNetSockNotSupported
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	object, err := r.allocateGuest(4)
	if err != nil {
		r.netLastError = brewNetNoMemory
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	var encoded [4]byte
	binary.LittleEndian.PutUint32(encoded[:], socketVTable)
	if err := r.cpu.WriteMemory(object, encoded[:]); err != nil {
		r.releaseGuest(object)
		return fmt.Errorf("initialize BREW socket: %w", err)
	}
	r.socketHandles[object] = &brewSocket{kind: kind}
	r.netLastError = 0
	return r.cpu.WriteRegister(cpu.RegisterR0, object)
}

func (r *Runtime) handleGuestSocketMethod(slot uint32) error {
	object, err := r.cpu.ReadRegister(cpu.RegisterR0)
	if err != nil {
		return fmt.Errorf("read BREW socket object: %w", err)
	}
	socket := r.socketHandles[object]
	if socket == nil {
		if r.releasedSocket(object) && (slot == socketReadableSlot || slot == socketWriteableSlot || slot == 4) {
			// A game may still call a socket it released inside that socket's
			// own callback. No OEM socket remains behind the stale pointer,
			// so a readiness request or Cancel does nothing on a handset.
			return r.cpu.WriteRegister(cpu.RegisterR0, 0)
		}
		return fmt.Errorf("BREW socket object 0x%08x is not open", object)
	}
	switch slot {
	case socketReadableSlot, socketWriteableSlot:
		if r.socketExchange != nil && object == r.ktfSocket {
			callback, err := r.socketCallback(object, slot)
			if err != nil {
				return err
			}
			if slot == socketReadableSlot {
				// Readable replaces the prior one-shot registration, even if a
				// datagram already made that callback runnable in this tick.
				r.timers = slices.DeleteFunc(r.timers, func(c brewCallback) bool {
					return c.socket == object && c.readinessSlot == socketReadableSlot
				})
				socket.readable = callback
				r.notifySocketReader(socket)
			} else if callback.function != 0 {
				r.queueCallback(callback)
			}
		}
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	case 4: // ISocket::Cancel
		socket.readable = brewCallback{}
		r.timers = slices.DeleteFunc(r.timers, func(c brewCallback) bool { return c.socket == object && c.readinessSlot != 0 })
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	case 6: // ISocket::GetLastError
		return r.cpu.WriteRegister(cpu.RegisterR0, socket.lastError)
	case 3: // IAStream::Read
		// A carrier socket is open once attached. Before its first datagram
		// a handset reports would-block, which games use to arm Readable.
		if r.socketExchange != nil && (socket.host != "" || object == r.ktfSocket) {
			return r.readSocket(socket)
		}
		fallthrough
	case 5, 7, 8, 9, 10, 11, 12, 13, 15:
		// GetPeerName, Connect, Bind, Write, WriteV, ReadV,
		// SendTo, RecvFrom, and IOCtl require a live network connection.
		socket.lastError = brewNetDown
		return r.cpu.WriteRegister(cpu.RegisterR0, brewNetError)
	default:
		return fmt.Errorf("unsupported BREW socket vtable slot %d", slot)
	}
}

func (r *Runtime) releaseSocket(object uint32) {
	socket := r.socketHandles[object]
	if socket == nil {
		return
	}
	socket.closed = true
	delete(r.socketHandles, object)
	r.timers = slices.DeleteFunc(r.timers, func(c brewCallback) bool { return c.socket == object })
	r.postedEvents = slices.DeleteFunc(r.postedEvents, func(e brewPostedEvent) bool { return e.socket == socket })
	if r.ktfSocket == object {
		r.ktfSocket = 0
	}
}

// releasedSocket reports a freed guest block that still holds the socket
// vtable, which is what a stale ISocket pointer reaches after Release.
func (r *Runtime) releasedSocket(object uint32) bool {
	if _, live := r.heapAllocated[object]; live {
		return false
	}
	var encoded [4]byte
	return r.cpu.ReadMemory(object, encoded[:]) == nil && binary.LittleEndian.Uint32(encoded[:]) == socketVTable
}

func (r *Runtime) socketCallback(object, readinessSlot uint32) (brewCallback, error) {
	fn, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return brewCallback{}, err
	}
	context, err := r.cpu.ReadRegister(cpu.RegisterR2)
	return brewCallback{function: fn, context: context, socket: object, readinessSlot: readinessSlot}, err
}

// netStatus reports the BREW 1.x NetState. The handset has no host network,
// but the modeled carrier keeps its PPP link open while the KTF service holds
// an attached socket. Gravity's network library polls this while it waits
// for a reply and abandons the exchange when the link reports closed.
func (r *Runtime) netStatus() uint32 {
	const (
		netPPPOpen   = 2
		netPPPClosed = 4
	)
	if r.socketExchange != nil && r.socketHandles[r.ktfSocket] != nil {
		return netPPPOpen
	}
	return netPPPClosed
}

func (r *Runtime) lookupVirtualHost() error {
	if r.socketExchange == nil {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	nameAddress, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return err
	}
	name, err := r.readCString(nameAddress)
	if err != nil {
		return err
	}
	ip, ok := protocol.BREWVirtualHost(name)
	if !ok {
		return r.cpu.WriteRegister(cpu.RegisterR0, 0)
	}
	callbackAddress, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return err
	}
	var callback [24]byte
	if err := r.cpu.ReadMemory(callbackAddress, callback[:]); err != nil {
		return err
	}
	resultAddress, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return err
	}
	var result [20]byte // BREW DNSResult contains a count followed by up to four IPv4 addresses.
	binary.LittleEndian.PutUint32(result[:], 1)
	copy(result[4:], ip[:])
	if err := r.cpu.WriteMemory(resultAddress, result[:]); err != nil {
		return err
	}
	if fn := binary.LittleEndian.Uint32(callback[16:]); fn != 0 {
		r.queueCallback(brewCallback{function: fn, context: binary.LittleEndian.Uint32(callback[20:]), socket: r.ktfSocket})
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, 0)
}

func (r *Runtime) ktfSocketMethod(slot uint32) error {
	switch slot {
	case 2: // Attach INetMgr and ISocket to the carrier interface.
		object, err := r.cpu.ReadRegister(cpu.RegisterR2)
		if err != nil {
			return err
		}
		r.ktfSocket = object
		if socket := r.socketHandles[object]; socket != nil {
			socket.failedSend = false
		}
	case 3: // Complete association asynchronously, with status 0 in r1.
		socket := r.socketHandles[r.ktfSocket]
		if socket != nil && r.socketExchange != nil {
			callback, err := r.socketCallback(r.ktfSocket, 0)
			if err != nil {
				return err
			}
			if callback.function != 0 {
				r.queueCallback(callback)
			}
		}
	case 5:
		return r.sendKTFDatagram()
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, 0)
}

func (r *Runtime) sendKTFDatagram() error {
	socket := r.socketHandles[r.ktfSocket]
	if r.socketExchange == nil || socket == nil || len(r.postedEvents) >= maxPostedEvents {
		return r.cpu.WriteRegister(cpu.RegisterR0, brewNetWait)
	}
	dataAddress, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return err
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return err
	}
	dest, err := r.cpu.ReadRegister(cpu.RegisterR3)
	if err != nil {
		return err
	}
	sp, err := r.cpu.ReadRegister(cpu.RegisterSP)
	if err != nil {
		return err
	}
	var portBytes [2]byte
	if err := r.cpu.ReadMemory(sp, portBytes[:]); err != nil {
		return err
	}
	port := binary.LittleEndian.Uint16(portBytes[:])
	result := brewNetError
	socket.lastError = brewNetDown
	// The handset reports completion through IApplet::HandleEvent after the
	// sending callback returns. Its status is a BREW net result independent
	// of the byte count: applets test it for 0, AEE_NET_WOULDBLOCK and
	// AEE_NET_ERROR.
	event := brewPostedEvent{classID: r.activeClassID, event: ktfSendComplete, wParam: brewNetError, socket: socket}
	var address [4]byte
	binary.LittleEndian.PutUint32(address[:], dest)
	host, named := protocol.BREWVirtualName(address)
	if !named {
		host = netip.AddrFrom4(address).String()
	}
	modeled := protocol.SocketEndpoint(host, port) != ""
	if !modeled && size > 0 && size <= maxBREWSocketBuffer && !socket.failedSend {
		// The carrier accepts a datagram for any address. That no service
		// answers shows only in the completion event and in later reads;
		// some libraries reuse their socket after reporting an immediate
		// failure through a synchronous ISHELL_SendEvent. A reader armed
		// before the send is woken to read that failure. Once a failed
		// completion has been reported, later datagrams fail at once.
		result = size
		r.notifySocketReader(socket)
	}
	if modeled && size > 0 && size <= maxBREWSocketBuffer {
		data := make([]byte, size)
		if err := r.cpu.ReadMemory(dataAddress, data); err != nil {
			return err
		}
		if r.exchangeDatagram(socket, host, port, data) {
			socket.host = host
			socket.port = port
			socket.written += uint64(size)
			result = size
			event.wParam = 0
		}
	}
	r.postedEvents = append(r.postedEvents, event)
	return r.cpu.WriteRegister(cpu.RegisterR0, result)
}

func (r *Runtime) exchangeDatagram(socket *brewSocket, host string, port uint16, data []byte) bool {
	room := uint64(maxBREWSocketBuffer - len(socket.incoming))
	reply, err := r.socketExchange(host, port, socket.written, data, room)
	if err != nil || uint64(len(reply)) > room {
		socket.lastError = brewNetDown
		return false
	}
	socket.lastError = 0
	socket.incoming = append(socket.incoming, reply...)
	r.notifySocketReader(socket)
	return true
}

func (r *Runtime) readSocket(socket *brewSocket) error {
	dest, err := r.cpu.ReadRegister(cpu.RegisterR1)
	if err != nil {
		return err
	}
	size, err := r.cpu.ReadRegister(cpu.RegisterR2)
	if err != nil {
		return err
	}
	if size != 0 && len(socket.incoming) == 0 {
		if socket.lastError != 0 {
			return r.cpu.WriteRegister(cpu.RegisterR0, brewNetError)
		}
		return r.cpu.WriteRegister(cpu.RegisterR0, brewNetWait)
	}
	count := min(size, uint32(len(socket.incoming)))
	if count != 0 {
		if err := r.cpu.WriteMemory(dest, socket.incoming[:count]); err != nil {
			return err
		}
		socket.incoming = socket.incoming[count:]
	}
	return r.cpu.WriteRegister(cpu.RegisterR0, count)
}

func (r *Runtime) notifySocketReader(socket *brewSocket) {
	if socket.readable.function != 0 && (len(socket.incoming) != 0 || socket.lastError != 0) {
		r.queueCallback(socket.readable)
		socket.readable = brewCallback{}
	}
}

func (r *Runtime) pollKTFSocket() {
	socket := r.socketHandles[r.ktfSocket]
	if r.socketExchange == nil || socket == nil || socket.readable.function == 0 || socket.port == 0 || !protocol.BREWCanPoll(socket.host, socket.port) || r.clock < socket.nextPoll {
		return
	}
	// Peer moves can arrive while the guest has no outgoing requests.
	// Use virtual time and stop polling when the one-shot reader is canceled.
	socket.nextPoll = r.clock + 250*time.Millisecond
	if !r.exchangeDatagram(socket, socket.host, socket.port, nil) {
		r.notifySocketReader(socket)
	}
}
