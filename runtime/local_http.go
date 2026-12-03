package runtime

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/mirusu400/aram-networkd/protocol"
)

// RankingEntry is the serializable personal best recorded by a virtual scoreboard.
type RankingEntry = protocol.RankingEntry

// RankingExchange optionally supplies a shared scoreboard response.
type RankingExchange = protocol.RankingExchange

// IsLocalHTTPURL reports whether this exact HTTP destination has a modeled server.
func IsLocalHTTPURL(rawURL string) bool { return protocol.IsLocalHTTPURL(rawURL) }

// ValidRankingEntries checks a stored board before a ranking server opens it.
func ValidRankingEntries(entries []RankingEntry) bool { return protocol.ValidRankingEntries(entries) }

// ResolveRankingRequest serves the same protocol in the offline model and a shared server.
func ResolveRankingRequest(entries []RankingEntry, method, rawURL string, payload []byte) ([]RankingEntry, []byte, int32) {
	return protocol.ResolveRankingRequest(entries, method, rawURL, payload)
}

// CompleteLocalHTTP answers a recognized pending request. Both the server
// change and replay-aware completion take effect only if the response queues.
func (s *Services) CompleteLocalHTTP(owner OwnerID, id ServiceID) (bool, error) {
	request, err := s.Network.request(owner, id)
	if err != nil {
		return false, err
	}
	routed := s.explicitHTTPRoute(request.url, replayHTTPRouted)
	if !routed && !IsLocalHTTPURL(request.url) {
		return false, nil
	}
	if request.state != ConnectionConnecting {
		return true, fmt.Errorf("%w: HTTP request must be pending", ErrInvalidState)
	}
	if routed {
		var headers []HTTPProperty
		var body []byte
		code := int32(200)
		if s.Replay.Mode() != ReplayPlayback {
			code, headers, body = s.HTTPRoutes.Exchange(request.method, request.url, sortedProperties(request.requestHeaders), slices.Clone(request.requestBody))
		}
		return true, s.completeHTTPResponse(owner, id, code, headers, body, s.Clock.Monotonic(), replayHTTPRouted, routeIdentity(request.url))
	}
	rankings, payload, code := ResolveRankingRequest(s.Network.rankings, request.method, request.url, request.requestBody)
	if s.RankingExchange != nil && s.Replay.Mode() != ReplayPlayback {
		code, payload = s.RankingExchange(request.method, request.url, slices.Clone(request.requestBody))
	}
	headers := []HTTPProperty{
		{Name: "Content-Type", Value: "text/plain"},
		{Name: "Content-Length", Value: strconv.Itoa(len(payload))},
	}
	if err := s.CompleteHTTPResponse(owner, id, code, headers, payload, s.Clock.Monotonic()); err != nil {
		return true, err
	}
	if request.responseCode >= 200 && request.responseCode < 300 {
		s.Network.rankings = rankings
	}
	return true, nil
}
