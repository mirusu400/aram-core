package runtime

import (
	"crypto/sha256"
	"encoding/binary"
)

// HTTPRouteProvider forwards explicitly selected guest destinations to a host
// service. Matches is a local configuration lookup. Exchange receives copies
// of guest data, and playback consumes the response captured during recording.
type HTTPRouteProvider interface {
	Matches(rawURL string) bool
	Exchange(method, rawURL string, headers []HTTPProperty, body []byte) (int32, []HTTPProperty, []byte)
}

const (
	replayHTTPRouteOpen = "http.route.open"
	replayHTTPRouted    = "http.route.response"
)

func routeIdentity(rawURL string) int64 {
	sum := sha256.Sum256([]byte(rawURL))
	return int64(binary.BigEndian.Uint64(sum[:]) | 1)
}

func (s *Services) explicitHTTPRoute(rawURL, event string) bool {
	if s.Replay.Mode() != ReplayPlayback {
		return s.HTTPRoutes != nil && s.HTTPRoutes.Matches(rawURL)
	}
	if int(s.Replay.cursor) >= len(s.Replay.entries) {
		return false
	}
	next := &s.Replay.entries[s.Replay.cursor]
	return next.Kind == ReplayNetworkResponse && next.Name == event && next.Aux == routeIdentity(rawURL)
}

// HandlesHTTPURL reports whether the guest has a configured or modeled
// destination. In playback, the recorded routing decision replaces host config.
func (s *Services) HandlesHTTPURL(rawURL string) bool {
	u, err := normalizeHTTPURL(rawURL, s.Network.limits.MaxNameBytes)
	if err != nil {
		return false
	}
	if IsLocalHTTPURL(u) {
		return true
	}
	if s.Replay.Mode() == ReplayPlayback && s.explicitHTTPRoute(u, replayHTTPRouteOpen) {
		return true
	}
	return s.explicitHTTPRoute(u, replayHTTPRouted)
}

// OpenHandledHTTP opens a descriptor only for a handled destination, returning
// zero for an offline URL. Recording the open separately from the response
// preserves allocation order even if a guest closes a request without sending it.
func (s *Services) OpenHandledHTTP(owner OwnerID, rawURL string) (ServiceID, error) {
	u, err := normalizeHTTPURL(rawURL, s.Network.limits.MaxNameBytes)
	if err != nil {
		return 0, nil
	}
	mode := s.Replay.Mode()
	routed := s.explicitHTTPRoute(u, replayHTTPRouteOpen)
	if !routed && !IsLocalHTTPURL(u) {
		return 0, nil
	}
	if mode == ReplayOff || !routed {
		return s.Network.OpenHTTP(owner, u)
	}
	before := s.Registry.Snapshot()
	id, err := s.Network.OpenHTTP(owner, u)
	if err != nil {
		return 0, err
	}
	entry := ReplayEntry{AtNS: int64(s.Clock.Monotonic()), Kind: ReplayNetworkResponse, Owner: owner, ServiceID: id, Name: replayHTTPRouteOpen, Aux: routeIdentity(u)}
	if mode == ReplayRecord {
		_, err = s.Replay.Record(entry)
	} else {
		err = s.Replay.Consume(entry)
	}
	if err != nil {
		delete(s.Network.http, id)
		_ = s.Registry.Restore(before)
		return 0, err
	}
	return id, nil
}
