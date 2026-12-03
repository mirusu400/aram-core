package ktf

import (
	"context"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
	shared "github.com/mirusu400/aram-core/runtime"
)

func TestKTFAppendCursorSurvivesJavaRename(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	call := func(fn func(context.Context, *Runtime) (uint32, error), args ...uint32) uint32 {
		t.Helper()
		setKTFWIPICCallArguments(t, r, args)
		value, err := fn(context.Background(), r)
		check(t, err)
		return value
	}
	name := writeKTFTestCString(t, r, "slot.tmp")
	first := call(ktfWIPICFileOpen, name, ktfWIPICFileWriteOnly, 0)
	second := call(ktfWIPICFileOpen, name, ktfWIPICFileWriteOnly, 0)
	data := writeKTFTestCString(t, r, "ABC")
	if n := call(ktfWIPICFileWrite, first, data, 3); n != 3 {
		t.Fatalf("first write = %d", n)
	}
	oldName := newJavaString(t, r, "slot.tmp")
	newName := newJavaString(t, r, "slot.dat")
	check(t, r.CPU.WriteRegister(cpu.RegisterR1, oldName))
	check(t, r.CPU.WriteRegister(cpu.RegisterR2, newName))
	_, err := r.handleFileSystemMethod("rename", "(Ljava/lang/String;Ljava/lang/String;)V")
	check(t, err)

	if n := call(ktfWIPICFileWrite, second, data, 1); n != 1 {
		t.Fatalf("second write = %d", n)
	}
	if pos := call(ktfWIPICFileTell, second); pos != 4 {
		t.Fatalf("append cursor = %d, want 4", pos)
	}
	if pos := call(ktfWIPICFileTell, first); pos != 3 {
		t.Fatalf("first cursor = %d, want 3", pos)
	}
	contents, err := r.Services.Storage.ReadFile(shared.NamespacePrivate, "slot.dat")
	check(t, err)
	if string(contents) != "ABCA" {
		t.Fatalf("renamed contents = %q", contents)
	}
}
