package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/mirusu400/aram-networkd/protocol"
)

// HasLocalSocketServer identifies only the supported retired TCP endpoints.
// Generic provider/replay sockets keep their existing explicit-response model.
func (n *Network) HasLocalSocketServer(owner OwnerID, id ServiceID) bool {
	socket, err := n.socket(owner, id)
	return err == nil && localServerKind(socket.host, socket.port, socket.socketType) != ""
}

// IsLocalSocketEndpoint reports which TCP destinations have offline handlers.
func IsLocalSocketEndpoint(host string, port uint16) bool {
	return localServerKind(host, port, 1) != ""
}

func localServerKind(host string, port uint16, socketType int32) string {
	if socketType != 1 {
		return ""
	}
	return protocol.SocketEndpoint(host, port)
}

// WriteSocketRequest sends guest bytes and serves supported offline protocols.
// A complete request, its response, and the parsing cursor commit atomically.
// Partial frames and the Funter filename live in serializable socket state.
func (s *Services) WriteSocketRequest(owner OwnerID, id ServiceID, data []byte) (int, error) {
	socket, err := s.Network.socket(owner, id)
	if err != nil {
		return 0, err
	}
	before := *socket
	kind := localServerKind(socket.host, socket.port, socket.socketType)
	// No local endpoint will consume these bytes. A host that carries them
	// elsewhere takes them with ConsumeSocketWritten as they arrive; otherwise
	// the newest are kept and the connection stays writable (issue #664).
	n, err := s.Network.socketWrite(owner, id, data, kind == "")
	if err != nil {
		return 0, err
	}
	if kind == "" {
		return n, nil
	}
	// For a local endpoint writeData holds only the bytes no complete frame has
	// consumed yet, and localCursor counts what the connection consumed so far.
	prior := socket.localCursor
	pending := socket.writeData
	maxReply := s.Network.limits.MaxBufferBytes - uint64(len(socket.readData))
	var files map[string][]byte
	if kind == "funter" {
		files = make(map[string][]byte)
		for _, file := range s.Storage.files {
			if file.namespace == NamespacePackage {
				files[strings.TrimPrefix(file.path, "/")] = file.data
			}
		}
	}
	result, err := protocol.ExchangeSocket(socket.host, socket.port, prior, socket.localFile, pending, files, s.Network.limits.MaxBufferBytes, maxReply)
	switch {
	case errors.Is(err, protocol.ErrQuota):
		err = fmt.Errorf("%w: %v", ErrLimitExceeded, err)
	case errors.Is(err, protocol.ErrInvalidFrame):
		err = fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	if err == nil && len(result.Response) > 0 {
		if kind != "funter" {
			result.Response, err = s.exchangeSocketResponse(owner, id, socket.host, socket.port, prior, pending[:result.Consumed], result.Response, maxReply)
		}
		if err == nil {
			err = s.InjectSocketResponse(owner, id, result.Response, s.Clock.Monotonic())
		}
	}
	if err != nil {
		// Replay-aware injection can restore Network onto new socket objects.
		*s.Network.sockets[id] = before
		return 0, err
	}
	// Dropping the served prefix keeps a long-lived connection from filling
	// the write buffer with bytes nothing will read again (issue #664).
	socket.writeData = append([]byte(nil), socket.writeData[result.Consumed:]...)
	socket.localCursor += uint64(result.Consumed)
	socket.localFile = result.File
	return n, nil
}
