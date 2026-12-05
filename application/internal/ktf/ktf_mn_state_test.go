package ktf

import (
	"maps"
	"testing"
)

// What the MN glue has resolved travels with the state: the guest image keeps
// the resolved entry points, and a call through one needs the arity that was
// recorded beside it (issue #667).
func TestKTFMNLinkTablesSurviveSaveRestore(t *testing.T) {
	r := newTestRuntime(t)
	plain, schema := saveKTFTestState(t, r)
	if schema >= ktfStateSchema {
		t.Fatalf("a runtime without an MN client was written as schema %d", schema)
	}

	r.mnInterface, r.mnGOT, r.mnContext = 0x1000, 0x2000, 0x3000
	members := map[string]uint32{"Game.run()V": 0x4000, "Game.tick(I)V": 0x4010}
	linked := map[uint32]bool{0x5000: true, 0x5100: true}
	words := map[uint32]int{0x6001: 2, 0x6101: -1, 0x6201: 0}
	r.mnMembers, r.mnLinkedLayouts, r.mnCallParameterWords = maps.Clone(members), maps.Clone(linked), maps.Clone(words)
	state, schema := saveKTFTestState(t, r)
	if schema != ktfStateSchema {
		t.Fatalf("an MN runtime was written as schema %d", schema)
	}

	// An older state leaves the runtime's own tables alone.
	restoreKTFTestState(t, r, plain)
	if !maps.Equal(r.mnCallParameterWords, words) || r.mnGOT != 0x2000 {
		t.Fatal("a state from before the tables were saved cleared them")
	}

	r.mnInterface, r.mnGOT, r.mnContext = 1, 2, 3
	r.mnMembers, r.mnLinkedLayouts, r.mnCallParameterWords = nil, nil, map[uint32]int{0x9999: 5}
	r.mnCallFrames = map[uint32]mnCallFrame{8: {}}
	restoreKTFTestState(t, r, state)
	if r.mnInterface != 0x1000 || r.mnGOT != 0x2000 || r.mnContext != 0x3000 ||
		!maps.Equal(r.mnMembers, members) || !maps.Equal(r.mnLinkedLayouts, linked) ||
		!maps.Equal(r.mnCallParameterWords, words) || len(r.mnCallFrames) != 0 {
		t.Fatalf("restored MN tables: members %v, linked %v, words %v", r.mnMembers, r.mnLinkedLayouts, r.mnCallParameterWords)
	}
}
