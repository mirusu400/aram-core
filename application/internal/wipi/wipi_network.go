package wipi

import (
	"bytes"
	"encoding/binary"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/mirusu400/aram-core/application/internal/guest"
	shared "github.com/mirusu400/aram-core/runtime"
)

// DeliverSocketRead fires the async read callback registered on the socket bound
// to serviceID once bytes have arrived (an EventNetworkReady "read" event). The
// immediate-data path in MC_netSetReadCB covers data already buffered at
// registration; this covers data that arrives afterwards, without which a guest
// that arms a read callback and waits for a server reply never wakes. Returns
// true if a callback was fired.
func (r *Runtime) DeliverSocketRead(serviceID shared.ServiceID) bool {
	for descriptor, id := range r.socketServices {
		if id != serviceID {
			continue
		}
		socket := r.sockets[descriptor]
		if socket == nil || r.syncSocketRead(socket) != nil || socket.readCallback == 0 {
			return false
		}
		if r.Services != nil && len(socket.readData) == 0 {
			return false
		}
		callback, parameter := socket.readCallback, socket.readParameter
		socket.readCallback, socket.readParameter = 0, 0
		r.EnqueueCallback(callback, uint32(descriptor), 0, parameter)
		return true
	}
	return false
}

// syncSocketRead moves provider bytes into the WIPI descriptor buffer once.
// Both callback delivery and polling reads use it; a response may arrive before
// the guest arms a callback, or the guest may read without one at all.
func (r *Runtime) syncSocketRead(socket *wipiSocket) error {
	if r.Services == nil {
		return nil
	}
	id := r.socketServices[socket.descriptor]
	if id == 0 {
		return nil
	}
	info, err := r.Services.Network.SocketInfo(r.ServiceOwner, id)
	if err != nil {
		return err
	}
	if len(socket.readData) >= int(maxWIPIString) {
		return nil
	}
	count := min(info.ReadBytes, uint64(maxWIPIString)-uint64(len(socket.readData)))
	if count == 0 {
		return nil
	}
	data, err := r.Services.Network.SocketRead(r.ServiceOwner, id, count)
	if err != nil {
		return err
	}
	socket.readData = append(socket.readData, data...)
	return nil
}

// answerOfflineCarrier acknowledges an LGT carrier request so an auth-gated
// title proceeds offline. The carrier protocol frames each message as
// [u32 len][u16 0xffff marker][u16 code][body]; a real carrier replies to a
// request with a matching success message. With the billing servers shut down
// ARAM cannot complete the exchange, so it synthesizes that acknowledgement:
// a reply carrying code+1 (the success response code) and an empty success
// body, which the title's dispatcher accepts to continue past its connecting
// screen.
func (r *Runtime) answerOfflineCarrier(socket *wipiSocket, request []byte) {
	var reply []byte
	switch {
	case len(request) >= 8 && request[4] == 0xff && request[5] == 0xff:
		// Binary carrier framing [u32 len][u16 0xffff][u16 code][body]: reply with
		// the matching success code (code+1) and that code's empty success body.
		code := binary.LittleEndian.Uint16(request[6:8]) + 1
		reply = offlineCarrierSuccess(code)
	case bytes.HasPrefix(request, []byte("MIDAS_TESTPHONE_AUTH ")):
		// MIDAS test-phone authentication expects a one-byte 0x0f success
		// response. Its receive callback checks that byte directly before
		// releasing the authentication wait.
		reply = []byte{0x0f}
	case isCarrierTextAuth(request):
		// Plaintext / length-prefixed carrier handshakes some LGT titles use
		// instead of the 0xffff framing (ENSLGT -> gavaplus, 09대박맞고's binary
		// carrier auth). The exact success payload is server-defined and the
		// servers are permanently gone, so echo the request as a minimal
		// acknowledgement that releases the title's connect-wait parser offline.
		reply = append([]byte(nil), request...)
	default:
		return
	}
	socket.readData = append(socket.readData, reply...)
	if socket.readCallback != 0 {
		callback, parameter := socket.readCallback, socket.readParameter
		socket.readCallback, socket.readParameter = 0, 0
		r.EnqueueCallback(callback, uint32(socket.descriptor), 0, parameter)
	}
}

// offlineCarrierDeviceInfoReply answers the device-information request (0x28a0)
// a title sends right after UserAuthentication succeeds.
const offlineCarrierDeviceInfoReply = 0x28a1

// offlineCarrierSuccess frames a successful reply to a 0xffff carrier request:
// status 0 followed by the body the reply code carries, with every field empty.
//
// The titles that speak this framing (테일즈위버 막시민편 and 루시안칼츠편,
// 던전앤파이터 귀검사, 메이플스토리 해적편) allocate exactly the declared
// length and then read the body at fixed offsets, most of them whatever the
// status says. Nearly every reply is [status][u16 message length][message];
// the device-information reply puts an 11-byte field between the status and
// the message. A bare status byte left the message length outside the reply,
// so a parser read it from whatever heap bytes followed its allocation:
// 루시안칼츠편 read 0xf81f there and copied that many bytes over its own .bss
// (issue #568). A zero-filled body keeps every read inside the reply, and the
// title shows an empty server message where the live server had its text.
func offlineCarrierSuccess(code uint16) []byte {
	const header = 8
	body := []byte{0} // status: success
	if code == offlineCarrierDeviceInfoReply {
		body = append(body, make([]byte, 11)...)
	}
	body = append(body, 0, 0) // empty server message
	reply := make([]byte, header, header+len(body))
	binary.LittleEndian.PutUint32(reply, uint32(header+len(body)))
	reply[4], reply[5] = 0xff, 0xff
	binary.LittleEndian.PutUint16(reply[6:], code)
	return append(reply, body...)
}

// isCarrierTextAuth reports whether a socket write is a plaintext/length-prefixed
// LGT carrier authentication request (as opposed to game traffic), so the
// offline responder answers only auth handshakes and leaves other sockets alone.
func isCarrierTextAuth(request []byte) bool {
	// ENSLGT: Fantasy4Ever's plaintext handshake to gavaplus.
	if len(request) >= 6 && string(request[:6]) == "ENSLGT" {
		return true
	}
	// 09대박맞고: a fixed 28-byte binary carrier-auth frame beginning 14 00 01 00.
	if len(request) == 28 && request[0] == 0x14 && request[1] == 0x00 &&
		request[2] == 0x01 && request[3] == 0x00 {
		return true
	}
	return false
}

func (r *Runtime) dispatchNetwork(name string) (guest.WIPIReturn, bool, error) {
	count, ok := networkArgumentCount(name)
	if !ok {
		return guest.WIPIReturn{}, false, nil
	}
	args, err := r.args(count)
	if err != nil {
		return guest.WIPIReturn{}, true, err
	}
	arg := func(index int) uint32 {
		if index >= len(args) {
			return 0
		}
		return args[index]
	}
	switch name {
	case "MC_netConnect":
		r.networkConnected = true
		r.Services.Device.SetNetworkAvailable(true)
		r.networkCallback = arg(0)
		r.networkParameter = arg(1)
		r.EnqueueCallback(arg(0), 0, arg(1))
		return guest.WIPIReturn{}, true, nil
	case "MC_netClose":
		r.networkConnected = false
		r.Services.Device.SetNetworkAvailable(false)
		return guest.WIPIReturn{}, true, nil
	case "MC_netSocket":
		if r.nextSocket <= 0 || r.nextSocket >= httpBodyDescriptorBase {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		serviceID, serviceErr := r.Services.Network.OpenSocket(
			r.ServiceOwner,
			int32(arg(0)),
			int32(arg(1)),
		)
		if serviceErr != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		descriptor := r.nextSocket
		r.nextSocket++
		r.sockets[descriptor] = &wipiSocket{
			descriptor: descriptor,
			domain:     int32(arg(0)),
			socketType: int32(arg(1)),
		}
		r.socketServices[descriptor] = serviceID
		return guest.WIPIReturn{Low: uint32(descriptor)}, true, nil
	case "MC_netSocketClose":
		if body := r.httpBody(arg(0)); body != nil {
			body.connected = false
			body.hasBodyFD = false
			return guest.WIPIReturn{}, true, nil
		}
		descriptor := int32(arg(0))
		if r.sockets[descriptor] == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if serviceID := r.socketServices[descriptor]; serviceID != 0 {
			if err := r.Services.Network.CloseSocket(
				r.ServiceOwner,
				serviceID,
				r.Services.Events,
			); err != nil {
				return guest.WIPIReturn{}, true, err
			}
			delete(r.socketServices, descriptor)
		}
		delete(r.sockets, descriptor)
		return guest.WIPIReturn{}, true, nil
	case "MC_netSocketConnect":
		socket := r.sockets[int32(arg(0))]
		if socket == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		socket.address = arg(1)
		socket.port = uint16(arg(2))
		serviceID := r.socketServices[socket.descriptor]
		host := wipiNetworkAddress(socket.address)
		if err := r.Services.Network.ConnectSocket(
			r.ServiceOwner,
			serviceID,
			host,
			socket.port,
		); err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if err := r.Services.CompleteSocketResponse(
			r.ServiceOwner,
			serviceID,
			true,
			r.Services.Clock.Monotonic(),
		); err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		socket.connected = true
		r.EnqueueCallback(arg(3), arg(0), 0, arg(4))
		return guest.WIPIReturn{}, true, nil
	case "MC_netSocketBind":
		socket := r.sockets[int32(arg(0))]
		if socket == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		socket.address = arg(1)
		socket.port = uint16(arg(2))
		if err := r.Services.Network.BindSocket(
			r.ServiceOwner,
			r.socketServices[socket.descriptor],
			wipiNetworkAddress(socket.address),
			socket.port,
		); err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		return guest.WIPIReturn{}, true, nil
	case "MC_netSocketAccept":
		listener := r.sockets[int32(arg(0))]
		if listener == nil || r.nextSocket <= 0 || r.nextSocket >= httpBodyDescriptorBase {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		descriptor := r.nextSocket
		r.nextSocket++
		accepted := *listener
		accepted.descriptor = descriptor
		accepted.connected = true
		accepted.readData = nil
		accepted.writeData = nil
		r.sockets[descriptor] = &accepted
		serviceID, serviceErr := r.Services.Network.OpenSocket(
			r.ServiceOwner,
			accepted.domain,
			accepted.socketType,
		)
		if serviceErr != nil {
			delete(r.sockets, descriptor)
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if serviceErr = r.Services.Network.ConnectSocket(
			r.ServiceOwner,
			serviceID,
			wipiNetworkAddress(accepted.address),
			accepted.port,
		); serviceErr == nil {
			serviceErr = r.Services.CompleteSocketResponse(
				r.ServiceOwner,
				serviceID,
				true,
				r.Services.Clock.Monotonic(),
			)
		}
		if serviceErr != nil {
			_ = r.Services.Network.CloseSocket(r.ServiceOwner, serviceID, r.Services.Events)
			delete(r.sockets, descriptor)
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		r.socketServices[descriptor] = serviceID
		return guest.WIPIReturn{Low: uint32(descriptor)}, true, nil
	case "MC_netSocketWrite", "MC_netSocketSendTo":
		socket := r.sockets[int32(arg(0))]
		length := int32(arg(2))
		if socket == nil || length < 0 || length > int32(maxWIPIString) ||
			len(socket.writeData)+int(length) > int(maxWIPIString) {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		data := make([]byte, length)
		if err := r.CPU.ReadMemory(arg(1), data); err != nil {
			return guest.WIPIReturn{}, true, err
		}
		if name == "MC_netSocketSendTo" {
			socket.address = arg(3)
			socket.port = uint16(arg(4))
		}
		if _, err := r.Services.WriteSocketRequest(
			r.ServiceOwner,
			r.socketServices[socket.descriptor],
			data,
		); err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		socket.writeData = append(socket.writeData, data...)
		if r.OfflineCarrierAuth && !r.Services.Network.HasLocalSocketServer(r.ServiceOwner, r.socketServices[socket.descriptor]) {
			r.answerOfflineCarrier(socket, data)
		}
		return guest.WIPIReturn{Low: uint32(len(data))}, true, nil
	case "MC_netSocketRead", "MC_netSocketRcvFrom":
		if body := r.httpBody(arg(0)); body != nil && name == "MC_netSocketRead" {
			if int32(arg(2)) < 0 {
				return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
			}
			data, err := r.Services.Network.HTTPRead(r.ServiceOwner, r.httpServices[body.descriptor], uint64(arg(2)))
			if err != nil {
				return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
			}
			if len(data) > 0 {
				if err := r.CPU.WriteMemory(arg(1), data); err != nil {
					return guest.WIPIReturn{}, true, err
				}
			}
			return guest.WIPIReturn{Low: uint32(len(data))}, true, nil
		}
		socket := r.sockets[int32(arg(0))]
		length := int32(arg(2))
		if socket == nil || length < 0 {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if err := r.syncSocketRead(socket); err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		read := min(len(socket.readData), int(length))
		if err := r.CPU.WriteMemory(arg(1), socket.readData[:read]); err != nil {
			return guest.WIPIReturn{}, true, err
		}
		socket.readData = append(socket.readData[:0], socket.readData[read:]...)
		if name == "MC_netSocketRcvFrom" {
			if arg(3) != 0 {
				if err := r.WriteU32(arg(3), socket.address); err != nil {
					return guest.WIPIReturn{}, true, err
				}
			}
			if arg(4) != 0 {
				var encoded [2]byte
				binary.LittleEndian.PutUint16(encoded[:], socket.port)
				if err := r.CPU.WriteMemory(arg(4), encoded[:]); err != nil {
					return guest.WIPIReturn{}, true, err
				}
			}
		}
		return guest.WIPIReturn{Low: uint32(read)}, true, nil
	case "MC_netSetReadCB":
		if r.httpBody(arg(0)) != nil {
			// A completed response can be read immediately, including EOF.
			r.EnqueueCallback(arg(1), arg(0), 0, arg(2))
			return guest.WIPIReturn{}, true, nil
		}
		socket := r.sockets[int32(arg(0))]
		if socket == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if err := r.syncSocketRead(socket); err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		socket.readCallback, socket.readParameter = arg(1), arg(2)
		if len(socket.readData) != 0 && socket.readCallback != 0 {
			r.EnqueueCallback(socket.readCallback, arg(0), 0, socket.readParameter)
			socket.readCallback, socket.readParameter = 0, 0
		}
		return guest.WIPIReturn{}, true, nil
	case "MC_netSetWriteCB":
		socket := r.sockets[int32(arg(0))]
		if socket == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		socket.writeCallback, socket.writeParameter = arg(1), arg(2)
		if socket.connected && socket.writeCallback != 0 {
			r.EnqueueCallback(socket.writeCallback, arg(0), 0, socket.writeParameter)
			socket.writeCallback, socket.writeParameter = 0, 0
		}
		return guest.WIPIReturn{}, true, nil
	case "MC_netGetMaxPacketLength":
		return guest.WIPIReturn{Low: 1460}, true, nil
	case "MC_netGetHostAddr":
		host, err := r.ReadCString(arg(1))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		address, ok := deterministicHostAddress(string(host))
		if !ok {
			address = ^uint32(0)
		}
		r.networkCallback = arg(2)
		r.networkParameter = arg(3)
		if arg(2) == 0 {
			return guest.WIPIReturn{Low: guest.WIPIReturnCode(guest.WIPIInvalid)}, true, nil
		}
		r.EnqueueCallback(arg(2), address, arg(3))
		return guest.WIPIReturn{}, true, nil
	default:
		return guest.WIPIReturn{}, false, nil
	}
}

func networkArgumentCount(name string) (int, bool) {
	switch name {
	case "MC_netClose", "MC_netGetMaxPacketLength":
		return 0, true
	case "MC_netSocketClose":
		return 1, true
	case "MC_netConnect", "MC_netSocket":
		return 2, true
	case "MC_netSocketWrite", "MC_netSocketRead", "MC_netSocketBind",
		"MC_netSocketAccept", "MC_netSetReadCB", "MC_netSetWriteCB":
		return 3, true
	case "MC_netGetHostAddr":
		return 4, true
	case "MC_netSocketConnect", "MC_netSocketSendTo", "MC_netSocketRcvFrom":
		return 5, true
	default:
		return 0, false
	}
}

func deterministicHostAddress(host string) (uint32, bool) {
	if strings.EqualFold(host, "localhost") {
		return 0x7f000001, true
	}
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return 0, false
	}
	return binary.BigEndian.Uint32(ip), true
}

func wipiNetworkAddress(address uint32) string {
	var encoded [4]byte
	binary.BigEndian.PutUint32(encoded[:], address)
	return net.IP(encoded[:]).String()
}

// NETHTTPCB receives (http fd, body socket, error, param). Reserve a range
// for body sockets so HTTPRead can keep the cursor in serializable services.
const httpBodyDescriptorBase = 1 << 30

func (r *Runtime) httpBody(fd uint32) *wipiHTTP {
	if fd < httpBodyDescriptorBase || fd >= 2*httpBodyDescriptorBase {
		return nil
	}
	body := r.http[int32(fd-httpBodyDescriptorBase)]
	if body == nil || !body.connected || !body.hasBodyFD {
		return nil
	}
	return body
}

func (r *Runtime) httpHeader(current *wipiHTTP, key string) (string, bool) {
	id := r.httpServices[current.descriptor]
	value, ok := r.Services.Network.HTTPResponseHeader(r.ServiceOwner, id, key)
	if ok {
		return value, true
	}
	switch strings.ToLower(key) {
	case "content-length":
		info, err := r.Services.Network.HTTPInfo(r.ServiceOwner, id)
		return strconv.FormatUint(info.ResponseBytes, 10), err == nil
	default:
		return "", false
	}
}

func (r *Runtime) dispatchHTTP(name string) (guest.WIPIReturn, bool, error) {
	count, ok := httpArgumentCount(name)
	if !ok {
		return guest.WIPIReturn{}, false, nil
	}
	args, err := r.args(count)
	if err != nil {
		return guest.WIPIReturn{}, true, err
	}
	arg := func(index int) uint32 {
		if index >= len(args) {
			return 0
		}
		return args[index]
	}
	request := func() *wipiHTTP { return r.http[int32(arg(0))] }
	switch name {
	case "MC_netHttpOpen":
		if r.nextHTTP <= 0 || r.nextHTTP >= httpBodyDescriptorBase {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		url, err := r.ReadCString(arg(0))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		serviceID, serviceErr := r.Services.Network.OpenHTTP(
			r.ServiceOwner,
			string(url),
		)
		if serviceErr != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		descriptor := r.nextHTTP
		r.nextHTTP++
		r.http[descriptor] = &wipiHTTP{
			descriptor: descriptor,
			url:        append([]byte(nil), url...),
			method:     []byte("GET"),
			properties: make(map[string][]byte),
		}
		r.httpServices[descriptor] = serviceID
		return guest.WIPIReturn{Low: uint32(descriptor)}, true, nil
	case "MC_netHttpClose":
		descriptor := int32(arg(0))
		if r.http[descriptor] == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if serviceID := r.httpServices[descriptor]; serviceID != 0 {
			if err := r.Services.Network.CloseHTTP(
				r.ServiceOwner,
				serviceID,
				r.Services.Events,
			); err != nil {
				return guest.WIPIReturn{}, true, err
			}
			delete(r.httpServices, descriptor)
		}
		delete(r.http, descriptor)
		return guest.WIPIReturn{}, true, nil
	case "MC_netHttpConnect":
		current := request()
		if current == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		serviceID := r.httpServices[current.descriptor]
		info, err := r.Services.Network.HTTPInfo(r.ServiceOwner, serviceID)
		if err != nil || info.State == shared.ConnectionConnected {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if info.State == shared.ConnectionNew {
			if err := r.syncHTTPRequest(current); err != nil {
				return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
			}
			if err := r.Services.Network.BeginHTTP(r.ServiceOwner, serviceID); err != nil {
				return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
			}
		}
		local, err := r.Services.CompleteLocalHTTP(r.ServiceOwner, serviceID)
		if err == nil && !local {
			err = r.Services.CompleteHTTPResponse(r.ServiceOwner, serviceID, 204, nil, nil, r.Services.Clock.Monotonic())
		}
		if err != nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		info, err = r.Services.Network.HTTPInfo(r.ServiceOwner, serviceID)
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		current.connected, current.code = true, info.ResponseCode
		bodyFD := ^uint32(0)
		if local {
			bodyFD = httpBodyDescriptorBase + arg(0)
			current.hasBodyFD = true
		}
		r.EnqueueCallback(arg(1), arg(0), bodyFD, 0, arg(2))
		return guest.WIPIReturn{}, true, nil
	case "MC_netHttpSetRequestMethod":
		current := request()
		if current == nil || int32(arg(3)) < 0 || arg(3) > maxWIPIString {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		method, err := r.ReadCString(arg(1))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		message := make([]byte, arg(3))
		if err := r.CPU.ReadMemory(arg(2), message); err != nil {
			return guest.WIPIReturn{}, true, err
		}
		previousMethod, previousRequest := current.method, current.request
		current.method, current.request = append([]byte(nil), method...), message
		if err := r.syncHTTPRequest(current); err != nil {
			current.method, current.request = previousMethod, previousRequest
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		return guest.WIPIReturn{}, true, nil
	case "MC_netHttpGetRequestMethod":
		return r.httpString(request(), arg(1), int32(arg(2)), func(current *wipiHTTP) []byte {
			return current.method
		})
	case "MC_netHttpSetRequestProperty":
		current := request()
		if current == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		key, err := r.ReadCString(arg(1))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		value, err := r.ReadCString(arg(2))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		property := string(key)
		previous, exists := current.properties[property]
		current.properties[property] = append([]byte(nil), value...)
		if err := r.syncHTTPRequest(current); err != nil {
			if exists {
				current.properties[property] = previous
			} else {
				delete(current.properties, property)
			}
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		return guest.WIPIReturn{}, true, nil
	case "MC_netHttpGetRequestProperty":
		current := request()
		if current == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		key, err := r.ReadCString(arg(1))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		value, ok := current.properties[string(key)]
		if !ok {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		count, err := r.writeCString(arg(2), value, int32(arg(3)))
		return guest.WIPIReturn{Low: count}, true, err
	case "MC_netHttpSetProxy":
		current := request()
		if current == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		current.proxyHost, current.proxyPort = arg(1), uint16(arg(2))
		return guest.WIPIReturn{}, true, nil
	case "MC_netHttpGetProxy":
		current := request()
		if current == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		if arg(1) != 0 {
			if err := r.WriteU32(arg(1), current.proxyHost); err != nil {
				return guest.WIPIReturn{}, true, err
			}
		}
		if arg(2) != 0 {
			var encoded [2]byte
			binary.LittleEndian.PutUint16(encoded[:], current.proxyPort)
			if err := r.CPU.WriteMemory(arg(2), encoded[:]); err != nil {
				return guest.WIPIReturn{}, true, err
			}
		}
		return guest.WIPIReturn{}, true, nil
	case "MC_netHttpGetResponseCode":
		if current := request(); current != nil {
			return guest.WIPIReturn{Low: uint32(current.code)}, true, nil
		}
		return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
	case "MC_netHttpGetResponseMessage":
		return r.httpString(request(), arg(1), int32(arg(2)), func(current *wipiHTTP) []byte {
			if current.code == 0 {
				return []byte("No Content")
			}
			return []byte(http.StatusText(int(current.code)))
		})
	case "MC_netHttpGetHeaderField":
		current := request()
		if current == nil {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		key, err := r.ReadCString(arg(1))
		if err != nil {
			return guest.WIPIReturn{}, true, err
		}
		value, ok := r.httpHeader(current, string(key))
		if !ok {
			return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
		}
		written, err := r.writeCString(arg(2), []byte(value), int32(arg(3)))
		return guest.WIPIReturn{Low: written}, true, err
	case "MC_netHttpGetLength":
		if current := request(); current != nil {
			info, err := r.Services.Network.HTTPInfo(r.ServiceOwner, r.httpServices[current.descriptor])
			return guest.WIPIReturn{Low: uint32(info.ResponseBytes)}, true, err
		}
		return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
	case "MC_netHttpGetType":
		return r.httpString(request(), arg(1), int32(arg(2)), func(current *wipiHTTP) []byte {
			if value, ok := r.httpHeader(current, "content-type"); ok {
				return []byte(value)
			}
			return []byte("application/octet-stream")
		})
	case "MC_netHttpGetEncoding":
		return r.httpString(request(), arg(1), int32(arg(2)), func(current *wipiHTTP) []byte {
			if value, ok := r.httpHeader(current, "content-encoding"); ok {
				return []byte(value)
			}
			return []byte("identity")
		})
	default:
		return guest.WIPIReturn{}, false, nil
	}
}

func (r *Runtime) syncHTTPRequest(current *wipiHTTP) error {
	if current == nil {
		return nil
	}
	names := make([]string, 0, len(current.properties))
	for name := range current.properties {
		names = append(names, name)
	}
	sort.Strings(names)
	properties := make([]shared.HTTPProperty, 0, len(names))
	for _, name := range names {
		properties = append(properties, shared.HTTPProperty{
			Name:  name,
			Value: string(current.properties[name]),
		})
	}
	return r.Services.Network.SetHTTPRequest(
		r.ServiceOwner,
		r.httpServices[current.descriptor],
		string(current.method),
		properties,
		current.request,
	)
}

func httpArgumentCount(name string) (int, bool) {
	switch name {
	case "MC_netHttpOpen", "MC_netHttpClose", "MC_netHttpGetResponseCode",
		"MC_netHttpGetLength":
		return 1, true
	case "MC_netHttpConnect":
		return 3, true
	case "MC_netHttpGetResponseMessage", "MC_netHttpGetRequestMethod",
		"MC_netHttpSetRequestProperty", "MC_netHttpSetProxy", "MC_netHttpGetProxy",
		"MC_netHttpGetType", "MC_netHttpGetEncoding":
		return 3, true
	case "MC_netHttpGetHeaderField", "MC_netHttpSetRequestMethod",
		"MC_netHttpGetRequestProperty":
		return 4, true
	default:
		return 0, false
	}
}

func (r *Runtime) httpString(
	current *wipiHTTP,
	output uint32,
	length int32,
	value func(*wipiHTTP) []byte,
) (guest.WIPIReturn, bool, error) {
	if current == nil {
		return guest.WIPIReturn{Low: ^uint32(0)}, true, nil
	}
	count, err := r.writeCString(output, value(current), length)
	return guest.WIPIReturn{Low: count}, true, err
}
