package skvm

import "testing"

// Closing a RecordStore writes host statics that a freshly created VM does not
// have yet. A state saved after that must still load into a new VM, and a VM
// that already has them must accept a state saved before (issue #672).
func TestSKVMStateLoadsAcrossLazilyCreatedHostStatics(t *testing.T) {
	create := func() *VM {
		vm, err := New(map[string][]byte{"Game": syntheticClass(t)})
		check(t, err)
		return vm
	}
	fresh := create()
	early, err := fresh.MarshalBinary()
	check(t, err)

	played := create()
	played.hostStatic[rmsVersionKey("save")] = IntValue(3)
	played.hostStatic[rmsModifiedKey("save")] = LongValue(1234)
	late, err := played.MarshalBinary()
	check(t, err)

	target := create()
	if err := target.UnmarshalBinary(late); err != nil {
		t.Fatalf("state saved after a RecordStore closed does not load into a new VM: %v", err)
	}
	if version, _ := target.hostStatic[rmsVersionKey("save")].Int(); version != 3 {
		t.Fatalf("record-store version after load = %d", version)
	}
	if err := played.UnmarshalBinary(early); err != nil {
		t.Fatalf("earlier state does not load into a VM that has closed a store: %v", err)
	}
	if _, kept := played.hostStatic[rmsVersionKey("save")]; kept {
		t.Fatal("loading an earlier state kept later record-store metadata")
	}
	// A key of the wrong kind is still refused.
	played.hostStatic[rmsVersionKey("save")] = LongValue(3)
	if err := played.UnmarshalBinary(late); err == nil {
		t.Fatal("a host static of a different kind was accepted")
	}
}
