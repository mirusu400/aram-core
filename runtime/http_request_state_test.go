package runtime

import "testing"

// One request's state must match what the whole-network snapshot reports for
// it, and must be refused to another owner (issue #672).
func TestHTTPRequestStateMatchesTheSnapshotEntry(t *testing.T) {
	network, owner, request := newHTTPStateFixture(t)
	single, err := network.HTTPRequestState(owner, request)
	if err != nil {
		t.Fatal(err)
	}
	var fromSnapshot *HTTPState
	for index, entry := range network.Snapshot().HTTP {
		if entry.ID == request {
			fromSnapshot = &network.Snapshot().HTTP[index]
		}
	}
	if fromSnapshot == nil {
		t.Fatal("the request is missing from the snapshot")
	}
	if single.URL != fromSnapshot.URL || single.Method != fromSnapshot.Method ||
		single.State != fromSnapshot.State || single.Owner != fromSnapshot.Owner ||
		string(single.RequestBody) != string(fromSnapshot.RequestBody) {
		t.Fatalf("single = %+v\nsnapshot = %+v", single, *fromSnapshot)
	}
	if _, err := network.HTTPRequestState(owner+1, request); err == nil {
		t.Fatal("another owner read the request")
	}
}

func newHTTPStateFixture(t *testing.T) (*Network, OwnerID, ServiceID) {
	t.Helper()
	network, err := NewNetwork(NewRegistry(16), NetworkLimits{})
	check(t, err)
	if _, err := network.OpenHTTP(1, "https://example.invalid/other"); err != nil {
		t.Fatal(err)
	}
	request, err := network.OpenHTTP(1, "https://example.invalid/resource")
	check(t, err)
	check(t, network.SetHTTPRequest(1, request, "POST", nil, []byte("request")))
	return network, 1, request
}
