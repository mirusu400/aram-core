package runtime

import "fmt"

// Schema 2 predates local protocol parsing. Keep its fixed-width field order
// separate from SocketState so old modeled sockets can resume without replaying
// previously written bytes as fresh requests to a newly supported server.
type socketStateV2 struct {
	ID                  ServiceID
	Owner               OwnerID
	Domain, Type        int32
	State               ConnectionState
	Host                string
	Address             uint32
	Port                uint16
	ReadData, WriteData []byte
}

type networkStateV2 struct {
	Limits  NetworkLimits
	Sockets []socketStateV2
	HTTP    []HTTPState
	Serial  []SerialState
}

type networkStateV3 struct {
	Limits  NetworkLimits
	Sockets []SocketState
	HTTP    []HTTPState
	Serial  []SerialState
}

// Before schema 5 a local endpoint kept every written byte and LocalCursor
// indexed into them. Schema 5 keeps only the unconsumed tail.
func dropConsumedLocalWrites(sockets []SocketState) error {
	for i := range sockets {
		socket := &sockets[i]
		if socket.LocalCursor > uint64(len(socket.WriteData)) {
			return fmt.Errorf("%w: invalid socket state %d", ErrInvalidState, i)
		}
		socket.WriteData = socket.WriteData[socket.LocalCursor:]
	}
	return nil
}

func decodeLegacyNetworkState(version uint32, data []byte) (NetworkState, error) {
	if version == 4 {
		// Schema 4 has the current field layout.
		var old NetworkState
		if err := decodeStateValue(data, &old); err != nil {
			return NetworkState{}, err
		}
		return old, dropConsumedLocalWrites(old.Sockets)
	}
	if version == 3 {
		var old networkStateV3
		if err := decodeStateValue(data, &old); err != nil {
			return NetworkState{}, err
		}
		return NetworkState{Limits: old.Limits, Sockets: old.Sockets, HTTP: old.HTTP, Serial: old.Serial},
			dropConsumedLocalWrites(old.Sockets)
	}
	var old networkStateV2
	if err := decodeStateValue(data, &old); err != nil {
		return NetworkState{}, err
	}
	current := NetworkState{Limits: old.Limits, HTTP: old.HTTP, Serial: old.Serial}
	if old.Sockets != nil {
		current.Sockets = make([]SocketState, len(old.Sockets))
	}
	for i, socket := range old.Sockets {
		current.Sockets[i] = SocketState{
			ID: socket.ID, Owner: socket.Owner, Domain: socket.Domain, Type: socket.Type,
			State: socket.State, Host: socket.Host, Address: socket.Address, Port: socket.Port,
			ReadData: socket.ReadData, WriteData: socket.WriteData,
		}
		if localServerKind(socket.Host, socket.Port, socket.Type) != "" {
			current.Sockets[i].LocalCursor = uint64(len(socket.WriteData))
			current.Sockets[i].WriteData = nil
		}
	}
	return current, nil
}
