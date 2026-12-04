package ktf

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// Dead Java objects stay in their host tables until a collection, which a
// large heap may not need for a long time. A save taken in between must not
// fail on the size of tables that are mostly garbage (issue #660).
func TestKTFStateSavesPastDeadObjectTableLimit(t *testing.T) {
	r := newTestRuntime(t)
	kept, err := r.NewJavaString("kept")
	check(t, err)
	r.AddGCRootWalker(func(mark func(uint32)) { mark(kept) })
	for index := 0; index <= maxKTFStateEntries; index++ {
		_, err := r.NewJavaString("dead " + strconv.Itoa(index))
		check(t, err)
	}
	if len(r.JavaStrings) <= maxKTFStateEntries {
		t.Fatalf("only %d strings recorded", len(r.JavaStrings))
	}
	var state bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&state)))
	if got := r.javaStringValue(kept); got != "kept" {
		t.Fatalf("reachable string after save = %q", got)
	}
	decoder := guest.StateDecoder{Reader: bytes.NewReader(state.Bytes())}
	if _, err := ParseState(r, &decoder); err != nil {
		t.Fatalf("parse the saved state: %v", err)
	}
}
