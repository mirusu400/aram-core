package skvm

import "testing"

func TestRMSQueriesReflectPerStoreUsage(t *testing.T) {
	vm, err := New(nil)
	check(t, err)
	const ownerName = "javax/microedition/rms/RecordStore"
	limit := vm.services.Storage.Snapshot().Limits.MaxRecordBytes
	if limit <= 64 || limit > 1<<31-1 {
		t.Fatalf("unexpected test quota %d", limit)
	}
	for i, name := range []string{"save", "other"} {
		id, err := vm.services.Storage.CreateRecordStore(vm.serviceOwner, name)
		check(t, err)
		ref := vm.newRecordStoreHandle(name, id)
		length := i*17 + 1
		first, err := vm.services.Storage.AddRecord(vm.serviceOwner, id, make([]byte, length))
		check(t, err)
		_, err = vm.services.Storage.AddRecord(vm.serviceOwner, id, make([]byte, 16))
		check(t, err)
		checkUsage := func(n int32) {
			t.Helper()
			got := mustInt(t, invokeTestNative(t, vm, ownerName, "getSize", "()I", ref))
			left := mustInt(t, invokeTestNative(t, vm, ownerName, "getSizeAvailable", "()I", ref))
			if got != n || left != int32(limit)-n {
				t.Fatalf("used %d available %d, want %d out of %d", got, left, n, limit)
			}
		}
		if size := mustInt(t, invokeTestNative(t, vm, ownerName, "getRecordSize", "(I)I", ref, IntValue(int32(first)))); size != int32(length) {
			t.Fatalf("record size = %d, want %d", size, length)
		}
		checkUsage(int32(length + 16))
		check(t, vm.services.Storage.SetRecord(vm.serviceOwner, id, first, make([]byte, 8)))
		checkUsage(24)
		check(t, vm.services.Storage.DeleteRecord(vm.serviceOwner, id, first))
		checkUsage(16)
	}
}
