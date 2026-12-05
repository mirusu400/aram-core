package ktf

import (
	"context"
	"testing"
)

// MC_netSocketAccept is not available on the handset: it answers an error
// at once and never calls back.
func TestKTFWIPICNetSocketAcceptAnswersAsTheHandsetDoes(t *testing.T) {
	r := newTestRuntime(t)
	accept := ktfWIPICHandler(ktfWIPICMasterNet, 12)
	for _, test := range []struct {
		callback uint32
		want     int32
	}{{0, -9}, {ImageBase | 1, -16}} {
		setKTFWIPICCallArguments(t, r, []uint32{3, test.callback, 0})
		got, err := accept(context.Background(), r)
		if err != nil || int32(got) != test.want {
			t.Fatalf("accept with callback 0x%08x = %d, %v; want %d", test.callback, int32(got), err, test.want)
		}
	}
	if len(r.pendingNetCallbacks) != 0 {
		t.Fatal("accept queued a callback")
	}
}
