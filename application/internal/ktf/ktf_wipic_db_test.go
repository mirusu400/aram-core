package ktf

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

// writeKTFTestCString stores a NUL-terminated name in guest memory.
func writeKTFTestCString(t *testing.T, runtime *Runtime, text string) uint32 {
	t.Helper()
	address := heapAlloc(t, runtime, uint32(len(text)+1), true)
	check(t, runtime.CPU.WriteMemory(address, []byte(text)))
	return address
}

func callKTFWIPICDB(
	t *testing.T,
	runtime *Runtime,
	slot int,
	arguments []uint32,
) uint32 {
	t.Helper()
	setKTFWIPICCallArguments(t, runtime, arguments)
	value, err := ktfWIPICHandler(ktfWIPICMasterDatabase, slot)(
		context.Background(),
		runtime,
	)
	if err != nil {
		t.Fatalf("database slot %d: %v", slot, err)
	}
	return value
}

// 컴투스포춘골프3D reads its save through the WIPI-C database interface and
// quits to its "first run" notice when MC_dbOpenDataBase answers -12. With the
// table unimplemented every call answered zero, so the title never wrote its
// defaults and later dereferenced the record it thought it had (issue #86).
func TestKTFWIPICDatabaseRoundTripsRecords(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	name := writeKTFTestCString(t, runtime, "FG_102")

	missing := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 128, 0, 1})
	if missing != ktfWIPICErrorNoEntry {
		t.Fatalf("open of a missing database = %d, want M_E_NOENT", int32(missing))
	}

	handle := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 128, 1, 1})
	if handle == 0 || int32(handle) < 0 {
		t.Fatalf("create-open returned handle %d", int32(handle))
	}
	if runtime.DatabaseStores["FG_102"] == nil {
		t.Fatal("create-open did not register the database store")
	}

	payload := heapAlloc(t, runtime, 8, true)
	check(t, runtime.CPU.WriteMemory(
		payload,
		[]byte{1, 2, 3, 4, 5, 6, 7, 8},
	))
	recordID := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotInsertRecord,
		[]uint32{handle, payload, 8})
	if recordID != 1 {
		t.Fatalf("first inserted record id = %d, want 1", int32(recordID))
	}

	ids := heapAlloc(t, runtime, 16, true)
	listed := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotListRecords,
		[]uint32{handle, ids, 16})
	if listed != 1 {
		t.Fatalf("listed %d records, want 1", int32(listed))
	}
	stored := readWords(t, runtime, ids, 1)
	if stored[0] != recordID {
		t.Fatalf("listed record id = %d, want %d", stored[0], recordID)
	}

	output := heapAlloc(t, runtime, 16, true)
	read := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotSelectRecord,
		[]uint32{handle, recordID, output, 16})
	if read != 8 {
		t.Fatalf("select returned %d bytes, want 8", int32(read))
	}
	readBack := make([]byte, 8)
	check(t, runtime.CPU.ReadMemory(output, readBack))
	for index, want := range []byte{1, 2, 3, 4, 5, 6, 7, 8} {
		if readBack[index] != want {
			t.Fatalf("record byte %d = %d, want %d", index, readBack[index], want)
		}
	}

	if count := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotNumberOfRecords,
		[]uint32{handle}); count != 1 {
		t.Fatalf("record count = %d, want 1", int32(count))
	}
	if size := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotRecordSize,
		[]uint32{handle}); size != 128 {
		t.Fatalf("record size = %d, want 128", int32(size))
	}
	callKTFWIPICDB(t, runtime, ktfWIPICDBSlotClose, []uint32{handle})

	// Reopening without create has to find the database the title just wrote.
	reopened := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 128, 0, 1})
	if reopened == 0 || int32(reopened) < 0 {
		t.Fatalf("reopen returned %d", int32(reopened))
	}
	if again := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotSelectRecord,
		[]uint32{reopened, recordID, output, 16}); again != 8 {
		t.Fatalf("reopened select returned %d bytes, want 8", int32(again))
	}
}

// MC_dbDeleteDataBase has to retire the backing record store as well: the
// title drops a stale save and immediately reopens the same name with create
// set, and that reopen fails if the store is still registered.
func TestKTFWIPICDatabaseDeleteAllowsRecreate(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	name := writeKTFTestCString(t, runtime, "FG_102")

	handle := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 128, 1, 1})
	if int32(handle) <= 0 {
		t.Fatalf("create-open returned %d", int32(handle))
	}
	if deleted := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotDeleteDatabase,
		[]uint32{name, 1}); deleted != 0 {
		t.Fatalf("delete returned %d, want 0", int32(deleted))
	}
	if runtime.DatabaseStores["FG_102"] != nil {
		t.Fatal("delete left the database store behind")
	}
	recreated := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 128, 1, 1})
	if int32(recreated) <= 0 {
		t.Fatalf("reopen after delete returned %d", int32(recreated))
	}
	if runtime.DatabaseStores["FG_102"] == nil {
		t.Fatal("reopen after delete did not recreate the store")
	}
}

// A handle the title never opened must not resolve to another database.
func TestKTFWIPICDatabaseRejectsUnknownHandles(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	for _, slot := range []int{
		ktfWIPICDBSlotClose,
		ktfWIPICDBSlotInsertRecord,
		ktfWIPICDBSlotSelectRecord,
		ktfWIPICDBSlotListRecords,
		ktfWIPICDBSlotNumberOfRecords,
	} {
		got := callKTFWIPICDB(t, runtime, slot, []uint32{9999, 0, 0, 0})
		if got != ktfWIPICErrorBadHandle {
			t.Fatalf(
				"slot %d on an unopened handle = %d, want a bad-handle error",
				slot,
				int32(got),
			)
		}
	}
}

// The record ids the interface hands out survive a save-state round trip so a
// title that reloads keeps reading the same profile.
func TestKTFWIPICDatabaseHandlesSurviveSnapshot(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	name := writeKTFTestCString(t, runtime, "FG_102")
	handle := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 128, 1, 1})
	if int32(handle) <= 0 {
		t.Fatalf("create-open returned %d", int32(handle))
	}
	saved := ktfMetadataSnapshot{
		WIPICDatabases:    guest.CloneMap(runtime.wipicDatabases),
		NextWIPICDatabase: runtime.nextWIPICDatabase,
	}
	runtime.wipicDatabases = nil
	runtime.nextWIPICDatabase = 0
	runtime.wipicDatabases = guest.CloneMap(saved.WIPICDatabases)
	runtime.nextWIPICDatabase = max(uint32(1), saved.NextWIPICDatabase)
	if runtime.wipicDatabases[handle] != "FG_102" {
		t.Fatalf("restore lost the open handle: %v", runtime.wipicDatabases)
	}
	if again := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotNumberOfRecords,
		[]uint32{handle}); int32(again) < 0 {
		t.Fatalf("restored handle no longer resolves: %d", int32(again))
	}
}

// ktfWIPICDatabaseListEncodesIDs keeps the id array little-endian so a guest
// reading it as M_Int32[] sees the ids the interface reported.
func TestKTFWIPICDatabaseListWritesLittleEndianIDs(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	name := writeKTFTestCString(t, runtime, "LIST")
	handle := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen,
		[]uint32{name, 4, 1, 1})
	payload := heapAlloc(t, runtime, 4, true)
	for range 3 {
		callKTFWIPICDB(t, runtime, ktfWIPICDBSlotInsertRecord,
			[]uint32{handle, payload, 4})
	}
	// Deleting the middle record must drop it from the listing while leaving
	// the ids around it untouched.
	callKTFWIPICDB(t, runtime, ktfWIPICDBSlotDeleteRecord,
		[]uint32{handle, 2})
	ids := heapAlloc(t, runtime, 12, true)
	listed := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotListRecords,
		[]uint32{handle, ids, 12})
	if listed != 2 {
		t.Fatalf("listed %d records, want 2", int32(listed))
	}
	encoded := make([]byte, 8)
	check(t, runtime.CPU.ReadMemory(ids, encoded))
	if binary.LittleEndian.Uint32(encoded) != 1 ||
		binary.LittleEndian.Uint32(encoded[4:]) != 3 {
		t.Fatalf("listed ids = %v, want 1 and 3", encoded)
	}
}

func TestKTFWIPICEmptyRecordRemainsListed(t *testing.T) {
	r := newScratchKTFRuntime(t)
	call := func(slot int, args ...uint32) uint32 { return callKTFWIPICDB(t, r, slot, args) }
	h := call(ktfWIPICDBSlotOpen, writeKTFTestCString(t, r, "scores"), 8, 1, 1)
	buf := writeKTFTestCString(t, r, "A")
	first := call(ktfWIPICDBSlotInsertRecord, h, buf, 1)
	empty := call(ktfWIPICDBSlotInsertRecord, h, buf, 0)
	if first != 1 || empty != 2 {
		t.Fatalf("record IDs = %d, %d", first, empty)
	}
	if got := call(ktfWIPICDBSlotUpdateRecord, h, first, buf, 0); got != 0 {
		t.Fatalf("empty update returned %d", got)
	}
	if got := call(ktfWIPICDBSlotNumberOfRecords, h); got != 2 {
		t.Fatalf("live records = %d, want 2", got)
	}
	if got := call(ktfWIPICDBSlotListRecords, h, 0, 0); got != 2 {
		t.Fatalf("listed %d empty records, want 2", got)
	}
	if got := call(ktfWIPICDBSlotDeleteRecord, h, first); got != 0 {
		t.Fatalf("delete returned %d", got)
	}
	if got := call(ktfWIPICDBSlotSelectRecord, h, empty, buf, 1); got != 0 {
		t.Fatalf("select live empty record = %d", int32(got))
	}
	for _, slot := range []int{ktfWIPICDBSlotSelectRecord, ktfWIPICDBSlotUpdateRecord, ktfWIPICDBSlotDeleteRecord} {
		if got := call(slot, h, first, buf, 1); got != ktfWIPICErrorNoEntry {
			t.Fatalf("slot %d on deleted record = %d, want M_E_NOENT", slot, int32(got))
		}
	}
	if got := call(ktfWIPICDBSlotNumberOfRecords, h); got != 1 {
		t.Fatalf("live records after deletion = %d, want 1", got)
	}
}

// A deleted record's slot is the next insert's, as on the handset, so a
// title that saves by deleting and inserting keeps one record id and the
// store does not grow with every save (issue #670).
func TestKTFWIPICDatabaseInsertReusesADeletedRecord(t *testing.T) {
	runtime := newScratchKTFRuntime(t)
	name := writeKTFTestCString(t, runtime, "SAVE")
	handle := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotOpen, []uint32{name, 8, 1, 1})
	payload := heapAlloc(t, runtime, 8, true)
	insert := func(value byte) uint32 {
		t.Helper()
		check(t, runtime.CPU.WriteMemory(payload, []byte{value, 0, 0, 0, 0, 0, 0, 0}))
		return callKTFWIPICDB(t, runtime, ktfWIPICDBSlotInsertRecord, []uint32{handle, payload, 8})
	}
	for want := uint32(1); want <= 3; want++ {
		if got := insert(byte(want)); got != want {
			t.Fatalf("insert %d returned id %d", want, int32(got))
		}
	}
	for save := 0; save < 100; save++ {
		if result := callKTFWIPICDB(t, runtime, ktfWIPICDBSlotDeleteRecord, []uint32{handle, 1}); result != 0 {
			t.Fatalf("delete = %d", int32(result))
		}
		if got := insert(byte(10 + save)); got != 1 {
			t.Fatalf("save %d was given record id %d, want the deleted record 1", save, int32(got))
		}
	}
	store := runtime.DatabaseStores["SAVE"]
	if len(store.Records) != 3 || store.Records[0][0] != 109 || store.Records[1][0] != 2 || store.Records[2][0] != 3 {
		t.Fatalf("store after 100 saves holds %d records", len(store.Records))
	}
	// With nothing deleted the next insert appends.
	if got := insert(4); got != 4 {
		t.Fatalf("insert with no deleted record returned id %d", int32(got))
	}
}
