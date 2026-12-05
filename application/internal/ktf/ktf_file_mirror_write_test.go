package ktf

import (
	"bytes"
	"testing"

	shared "github.com/mirusu400/aram-core/runtime"
)

// The runtime's copy of a private file must match the stored file after
// writes at the end, in the middle and past the end (issue #670).
func TestKTFFileMirrorTracksWritesWithoutRereadingTheFile(t *testing.T) {
	runtime := newTestRuntime(t)
	const name = "/save.dat"
	check(t, runtime.Services.Storage.WriteFile(shared.NamespacePrivate, name, []byte("0123456789")))
	runtime.FileData[name] = []byte("0123456789")
	service, err := runtime.Services.Storage.Open(
		runtime.ServiceOwner, shared.NamespacePrivate, name, shared.OpenRead|shared.OpenWrite,
	)
	check(t, err)
	write := func(offset int64, data string) {
		t.Helper()
		_, err := runtime.Services.Storage.Seek(runtime.ServiceOwner, service, offset, shared.SeekStart)
		check(t, err)
		cursor, err := runtime.Services.Storage.WriteWithLimit(runtime.ServiceOwner, service, []byte(data), 1<<20)
		check(t, err)
		check(t, runtime.mirrorFileWrite(name, cursor, []byte(data)))
		stored, err := runtime.Services.Storage.ReadFile(shared.NamespacePrivate, name)
		check(t, err)
		if !bytes.Equal(runtime.FileData[name], stored) {
			t.Fatalf("after writing %q at %d: mirror %q, file %q", data, offset, runtime.FileData[name], stored)
		}
	}
	write(3, "abc")
	write(10, "tail")
	write(20, "gap")

	// A copy that has fallen out of step is read back whole.
	runtime.FileData[name] = []byte("stale")
	write(0, "x")
}
