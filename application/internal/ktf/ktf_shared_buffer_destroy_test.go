package ktf

import (
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// Shared.destroyBuf of a byte array that is no shared buffer must not remove
// the default shared buffer, whose key is the empty name an unknown array also
// maps to (issue #670).
func TestKTFDestroyUnknownSharedBufferKeepsDefault(t *testing.T) {
	r := newTestRuntime(t)
	shared, err := r.newJavaByteArray(make([]byte, 8))
	check(t, err)
	stranger, err := r.newJavaByteArray(make([]byte, 8))
	check(t, err)
	r.sharedBuffers[""] = shared

	check(t, r.CPU.WriteRegister(cpu.RegisterR1, stranger))
	_, err = r.handleMSFSharedMethod("destroyBuf", "([B)V")
	check(t, err)
	if r.sharedBuffers[""] != shared {
		t.Fatal("destroying an unrelated array removed the default shared buffer")
	}

	check(t, r.CPU.WriteRegister(cpu.RegisterR1, shared))
	_, err = r.handleMSFSharedMethod("destroyBuf", "([B)V")
	check(t, err)
	if _, kept := r.sharedBuffers[""]; kept {
		t.Fatal("destroying the default shared buffer left it registered")
	}
}
