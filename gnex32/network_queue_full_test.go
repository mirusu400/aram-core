package gnex32

import "testing"

// With no host transport taking requests, a title that keeps retrying must
// not be ended by the request queue filling (issue #674).
func TestNetworkRequestQueueDropsTheOldestWhenFull(t *testing.T) {
	r := &Runtime{nextNetworkRequest: 1}
	for attempt := 0; attempt < maxGNEX32NetworkRequests+10; attempt++ {
		if err := r.enqueueNetworkRequest(NetworkRequest{Kind: NetworkRequestDisconnect}); err != nil {
			t.Fatalf("request %d: %v", attempt, err)
		}
	}
	if len(r.networkRequests) != maxGNEX32NetworkRequests {
		t.Fatalf("queue holds %d requests", len(r.networkRequests))
	}
	if first := r.networkRequests[0].Sequence; first != 11 {
		t.Fatalf("oldest kept request has sequence %d, want 11", first)
	}
}
