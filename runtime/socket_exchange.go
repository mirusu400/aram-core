package runtime

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/mirusu400/aram-networkd/protocol"
)

type SocketExchange = protocol.SocketExchange

const replaySocketExchangeFailure = "socket.exchange.failure"
const replaySocketProvider = "socket.provider.available"

var ErrSocketExchangeUnavailable = errors.New("virtual socket service unavailable")

// SocketProviderAvailable reports whether the virtual handset has carrier data.
// Older recordings predate carrier attachment and start offline.
func (s *Services) SocketProviderAvailable(owner OwnerID) (bool, error) {
	available := s.SocketExchange != nil
	entry := ReplayEntry{Kind: ReplayDeviceResponse, Name: replaySocketProvider,
		Owner: owner, AtNS: int64(s.Clock.Monotonic()), Value: boolValue(available)}
	switch s.Replay.Mode() {
	case ReplayRecord:
		_, err := s.Replay.Record(entry)
		return available, err
	case ReplayPlayback:
		next, ok := s.Replay.Peek()
		if !ok || next.Name != replaySocketProvider {
			return false, nil
		}
		entry.Value = boolValue(next.Value == 1)
		return entry.Value == 1, s.Replay.Consume(entry)
	default:
		return available, nil
	}
}

// Successful exchange bytes are serialized by InjectSocketResponse, just
// like offline replies. A rejected online write is also observable by the
// guest. Record that outcome so offline playback reproduces a retry exactly.
func (s *Services) exchangeSocketResponse(owner OwnerID, id ServiceID, host string, port uint16,
	prior uint64, frame, local []byte, maxReply uint64) ([]byte, error) {
	mode := s.Replay.Mode()
	if mode != ReplayPlayback && s.SocketExchange == nil {
		return local, nil
	}
	failure := func() ReplayEntry {
		h := sha256.New()
		h.Write([]byte(host))
		var endpoint [10]byte
		binary.BigEndian.PutUint16(endpoint[:2], port)
		binary.BigEndian.PutUint64(endpoint[2:], prior)
		h.Write(endpoint[:])
		h.Write(frame)
		return ReplayEntry{AtNS: int64(s.Clock.Monotonic()), Kind: ReplayNetworkResponse,
			Owner: owner, ServiceID: id, Name: replaySocketExchangeFailure,
			Aux: int64(binary.BigEndian.Uint64(h.Sum(nil)) | 1)}
	}
	if mode == ReplayPlayback {
		if entry, ok := s.Replay.Peek(); ok && entry.Name == replaySocketExchangeFailure {
			if err := s.Replay.Consume(failure()); err != nil {
				return nil, err
			}
			return nil, ErrSocketExchangeUnavailable
		}
		return local, nil
	}
	reply, err := s.SocketExchange(host, port, prior, slices.Clone(frame), maxReply)
	if err == nil && (len(reply) == 0 || uint64(len(reply)) > maxReply) {
		err = fmt.Errorf("invalid reply length %d", len(reply))
	}
	if err == nil {
		return reply, nil
	}
	if mode == ReplayRecord {
		if _, recordErr := s.Replay.Record(failure()); recordErr != nil {
			return nil, recordErr
		}
	}
	return nil, fmt.Errorf("%w: %v", ErrSocketExchangeUnavailable, err)
}
