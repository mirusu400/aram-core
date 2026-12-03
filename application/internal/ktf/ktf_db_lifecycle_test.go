package ktf

import (
	"bytes"
	"context"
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
