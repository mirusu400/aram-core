package core

import "github.com/mirusu400/aram-networkd/protocol"

type NetworkRequestKind = protocol.NetworkRequestKind
type NetworkRequest = protocol.NetworkRequest
type NetworkTransportMachine = protocol.NetworkTransportMachine

const (
	MaxNetworkHostBytes      = protocol.MaxNetworkHostBytes
	MaxNetworkPayloadBytes   = protocol.MaxNetworkPayloadBytes
	NetworkRequestConnect    = protocol.NetworkRequestConnect
	NetworkRequestWrite      = protocol.NetworkRequestWrite
	NetworkRequestDisconnect = protocol.NetworkRequestDisconnect
)
