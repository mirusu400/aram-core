package wipi

import (
	"bytes"
	"testing"
)

// A record update the storage service refuses must leave the adapter's copy
// of the record as it was, or the two disagree for the rest of the session
// (issue #671).
func TestWIPIDatabaseUpdateRefusedByStorageLeavesTheMirrorAlone(t *testing.T) {
	runtime := newPublicRuntime(t)
	name, err := runtime.Heap.Allocate(32, true)
	check(t, err)
	if _, err := runtime.writeCString(name, []byte("scores"), -1); err != nil {
		t.Fatal(err)
	}
	database := int32(dispatchPublicAPI(t, runtime, "MC_dbOpenDataBase", name, 8, 1, 0).Low)
	record, err := runtime.Heap.Allocate(8, true)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(record, []byte("score-1")))
	recordID := dispatchPublicAPI(t, runtime, "MC_dbInsertRecord", uint32(database), record, 7).Low
	if recordID != 1 {
		t.Fatalf("record ID = %d", recordID)
	}
	key := runtime.DatabaseHandles[database]
	check(t, runtime.Services.Storage.DeleteRecord(runtime.ServiceOwner, runtime.DatabaseServices[key], 1))

	check(t, runtime.CPU.WriteMemory(record, []byte("changed")))
	if got := dispatchPublicAPI(t, runtime, "MC_dbUpdateRecord", uint32(database), 1, record, 7).Low; got != ^uint32(0) {
		t.Fatalf("update of a record the service no longer has = %#x", got)
	}
	if got := runtime.Databases[key].Records[1]; !bytes.Equal(got[:7], []byte("score-1")) {
		t.Fatalf("refused update changed the mirror to %q", got)
	}
}
