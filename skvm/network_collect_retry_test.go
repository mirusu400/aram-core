package skvm

import "testing"

// A title that opens a connection per request and never closes it must not
// lose the network after 128 requests: dropped connections are collected when
// the limit is reached (issue #672).
func TestSKVMDroppedConnectionsAreCollectedAtTheLimit(t *testing.T) {
	for _, address := range []string{"http://example.test/score", "socket://127.0.0.1:9000"} {
		vm, err := New(map[string][]byte{"Game": syntheticClass(t)})
		check(t, err)
		for request := 0; request < 400; request++ {
			if _, err := vm.openConnection(address, ""); err != nil {
				t.Fatalf("%s: connection %d failed: %v", address, request, err)
			}
		}
	}
}
