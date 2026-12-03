package wipi

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"

	shared "github.com/mirusu400/aram-core/runtime"
	"github.com/mirusu400/aram-networkd/protocol"
)

func (r *Runtime) answerOfflineCarrier(socket *wipiSocket, request []byte) error {
	if !protocol.IsLGTCarrierRequest(request) {
		return nil
	}
	reply, err := r.carrierReply(socket, request)
	if err != nil || len(reply) == 0 {
		return err
	}
	if len(reply) > int(maxWIPIString)-len(socket.readData) {
		return fmt.Errorf("WIPI carrier reply exceeds socket buffer")
	}
	socket.readData = append(socket.readData, reply...)
	if socket.readCallback != 0 {
		callback, parameter := socket.readCallback, socket.readParameter
		socket.readCallback, socket.readParameter = 0, 0
		r.EnqueueCallback(callback, uint32(socket.descriptor), 0, parameter)
	}
	return nil
}

func (r *Runtime) carrierReply(socket *wipiSocket, request []byte) ([]byte, error) {
	if r.Services == nil {
		return protocol.LGTCarrierReply(request), nil
	}
	replay := r.Services.Replay
	const event = "wipi.carrier.reply"
	var reply []byte
	if replay.Mode() == shared.ReplayPlayback {
		next, ok := replay.Peek()
		if !ok || next.Name != event {
			// Embedded exchanges, including older recordings, are deterministic.
			return protocol.LGTCarrierReply(request), nil
		}
		reply = next.Data
	} else if r.CarrierExchange == nil {
		return protocol.LGTCarrierReply(request), nil
	} else {
		reply = r.CarrierExchange(slices.Clone(request))
	}
	if len(reply) > int(maxWIPIString)-len(socket.readData) {
		return nil, fmt.Errorf("WIPI carrier reply exceeds socket buffer")
	}
	if replay.Mode() == shared.ReplayOff {
		return reply, nil
	}
	digest := sha256.Sum256(request)
	entry := shared.ReplayEntry{
		Kind: shared.ReplayNetworkResponse, Name: event,
		Owner: r.ServiceOwner, ServiceID: r.socketServices[socket.descriptor],
		AtNS: int64(r.Services.Clock.Monotonic()), Aux: int64(binary.LittleEndian.Uint64(digest[:])),
		Data: reply,
	}
	if replay.Mode() == shared.ReplayPlayback {
		return reply, replay.Consume(entry)
	}
	_, err := replay.Record(entry)
	return reply, err
}
