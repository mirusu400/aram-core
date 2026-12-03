package ktf

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

func TestJavaDatabaseDeletionAndRecordCount(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	name := newJavaString(t, r, "Scores")
	call := func(method, signature string, args ...uint32) uint32 {
		t.Helper()
		for i, arg := range args {
			check(t, r.CPU.WriteRegister(uint32(i+1), arg))
		}
		v, err := r.handleDataBaseMethod(context.Background(), method, signature)
		check(t, err)
		return v
	}
	open := func() uint32 {
		return call("openDataBase", "(Ljava/lang/String;IZ)Lorg/kwis/msp/db/DataBase;", name, 8, 1)
	}
	first, second := open(), open()
	raw, err := r.newJavaByteArray([]byte("ABC"))
	check(t, err)
	call("insertRecord", "([B)I", first, raw)
	call("insertRecord", "([B)I", first, raw)
	call("deleteRecord", "(I)V", second, 0)
	if got := call("getNumberOfRecords", "()I", first); got != 1 {
		t.Errorf("live record count = %d, want 1", got)
	}
	ids := call("sortRecord", "(Lorg/kwis/msp/db/DataFilter;Lorg/kwis/msp/db/DataComparator;)[I", second, 0, 0)
	n, err := r.javaArrayLength(ids)
	check(t, err)
	fields, err := r.ReadU32(ids)
	check(t, err)
	id, err := r.ReadU32(fields + 8)
	check(t, err)
	if n != 1 || id != 1 {
		t.Fatalf("remaining record count=%d ID=%d", n, id)
	}
	call("closeDataBase", "()V", first)
	if r.databases[first] != nil || r.databases[second] == nil {
		t.Error("close did not release exactly one instance")
	}
	call("deleteDataBase", "(Ljava/lang/String;)V", name)
	var output bytes.Buffer
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(&output)))
	decoder := guest.StateDecoder{Reader: bytes.NewReader(output.Bytes())}
	saved, err := ParseState(r, &decoder)
	check(t, err)
	var started bool
	check(t, RestoreState(r, r.CPU, saved, &started))
	newDB := open()
	if r.databases[second] != nil || call("getNumberOfRecords", "()I", newDB) != 0 {
		t.Fatal("old handle or records survived deletion")
	}
}

func TestImportRetiresOnlyMissingDatabaseHandles(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	open := func(name string) (java, native uint32) {
		t.Helper()
		addr := newJavaString(t, r, name)
		for i, value := range []uint32{addr, 8, 1} {
			check(t, r.CPU.WriteRegister(uint32(i+1), value))
		}
		java, err := r.handleDataBaseMethod(context.Background(), "openDataBase", "(Ljava/lang/String;IZ)Lorg/kwis/msp/db/DataBase;")
		check(t, err)
		native = callKTFWIPICDB(t, r, ktfWIPICDBSlotOpen, []uint32{writeKTFTestCString(t, r, name), 8, 0, 1})
		return java, native
	}
	keepJava, keepNative := open("scores")
	saved := r.Services.Storage.ExportPersistence()
	dropJava, dropNative := open("temporary")
	check(t, r.Services.Storage.ImportPersistence(saved))
	check(t, r.AdoptPersistedDatabases())
	if r.databases[keepJava] != r.DatabaseStores["scores"] || r.wipicDatabases[keepNative] != "scores" {
		t.Fatal("restoring scores lost its open handles")
	}
	if r.databases[dropJava] != nil || r.wipicDatabases[dropNative] != "" {
		t.Fatal("handles to the removed database survived")
	}
	check(t, WriteState(r, r.CPU, true, guest.NewStateWriter(io.Discard)))
}

func TestLegacyDatabaseWidthSurvivesStateUntilGuestReopens(t *testing.T) {
	r := newTestRuntime(t)
	call := func(slot int, args ...uint32) uint32 { return callKTFWIPICDB(t, r, slot, args) }
	name := writeKTFTestCString(t, r, "scores")
	h := call(ktfWIPICDBSlotOpen, name, 128, 1, 1)
	if id := call(ktfWIPICDBSlotInsertRecord, h, writeKTFTestCString(t, r, "ABC"), 3); id != 1 {
		t.Fatalf("insert = %d", id)
	}
	legacy := r.Services.Storage.ExportPersistence()
	target := newTestRuntime(t)
	check(t, target.Services.Storage.ImportPersistence(legacy))
	check(t, target.AdoptPersistedDatabases())
	if before := target.DatabaseStores["scores"].RecordSize; before != 3 {
		t.Fatalf("legacy fallback = %d, want 3", before)
	}
	if sizes := target.DatabaseRecordSizes(); len(sizes) != 0 {
		t.Fatalf("inferred width was exported as declared: %v", sizes)
	}
	var buf bytes.Buffer
	check(t, WriteState(target, target.CPU, true, guest.NewStateWriter(&buf)))
	decoder := guest.StateDecoder{Reader: bytes.NewReader(buf.Bytes())}
	saved, err := ParseState(target, &decoder)
	check(t, err)
	var started bool
	check(t, RestoreState(target, target.CPU, saved, &started))
	name = writeKTFTestCString(t, target, "scores")
	h = callKTFWIPICDB(t, target, ktfWIPICDBSlotOpen, []uint32{name, 128, 0, 1})
	if width := callKTFWIPICDB(t, target, ktfWIPICDBSlotRecordSize, []uint32{h}); width != 128 {
		t.Fatalf("reopened width = %d, want 128", width)
	}
	if sizes := target.DatabaseRecordSizes(); len(sizes) != 1 || sizes[0].RecordSize != 128 {
		t.Fatalf("declared widths after open = %v", sizes)
	}
}
