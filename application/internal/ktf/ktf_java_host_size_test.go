package ktf

import (
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
)

// What a Vector or StringBuffer holds lives in host tables, outside the guest
// heap. A size that heap could never hold is OutOfMemoryError, as on the
// handset, and must not be taken from the host instead (issue #687).
func TestKTFVectorSetSizeBeyondTheHeapThrowsOutOfMemoryError(t *testing.T) {
	runtime := newTestRuntime(t)
	vector := newHostObject(t, runtime, "java/util/Vector")
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR1, vector))
	_, err := runtime.handleVectorMethod("<init>", "()V")
	check(t, err)
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, 7))
	_, err = runtime.handleVectorMethod("addElement", "(Ljava/lang/Object;)V")
	check(t, err)

	// The smallest refused size first: without the limit it is allocated.
	for _, size := range []uint32{guest.HeapSize/4 + 1, 0x7fffffff} {
		runtime.LastJavaThrowName = ""
		check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, size))
		_, err = runtime.handleVectorMethod("setSize", "(I)V")
		if err == nil || runtime.LastJavaThrowName != "java/lang/OutOfMemoryError" {
			t.Fatalf("setSize(%d): error=%v exception=%q", size, err, runtime.LastJavaThrowName)
		}
		if got := runtime.Vectors[vector]; len(got) != 1 || got[0] != 7 {
			t.Fatalf("a refused setSize(%d) left %d elements", size, len(got))
		}
	}

	// Growing and shrinking within the heap still work.
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, 5))
	_, err = runtime.handleVectorMethod("setSize", "(I)V")
	check(t, err)
	if got := runtime.Vectors[vector]; len(got) != 5 || got[0] != 7 || got[4] != 0 {
		t.Fatalf("setSize(5) left %v", got)
	}
	capacity, err := runtime.handleVectorMethod("capacity", "()I")
	check(t, err)
	if capacity < 5 {
		t.Fatalf("capacity after setSize(5) = %d", capacity)
	}
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, 0))
	_, err = runtime.handleVectorMethod("setSize", "(I)V")
	check(t, err)
	if got := runtime.Vectors[vector]; len(got) != 0 {
		t.Fatalf("setSize(0) left %d elements", len(got))
	}
}

func TestKTFStringBufferSetLengthBeyondTheHeapThrowsOutOfMemoryError(t *testing.T) {
	runtime := newTestRuntime(t)
	buffer := newHostObject(t, runtime, "java/lang/StringBuffer")
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR1, buffer))
	_, err := runtime.handleStringBufferMethod("<init>", "()V")
	check(t, err)
	runtime.appendStringBuffer(buffer, "ab")

	for _, length := range []uint32{guest.HeapSize/2 + 1, 0x7fffffff} {
		runtime.LastJavaThrowName = ""
		check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, length))
		_, err = runtime.handleStringBufferMethod("setLength", "(I)V")
		if err == nil || runtime.LastJavaThrowName != "java/lang/OutOfMemoryError" {
			t.Fatalf("setLength(%d): error=%v exception=%q", length, err, runtime.LastJavaThrowName)
		}
		if got := runtime.stringBuffers[buffer]; got != "ab" {
			t.Fatalf("a refused setLength(%d) left %d bytes", length, len(got))
		}
	}

	check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, 4))
	_, err = runtime.handleStringBufferMethod("setLength", "(I)V")
	check(t, err)
	if got := runtime.stringBuffers[buffer]; got != "ab\x00\x00" {
		t.Fatalf("setLength(4) left %q", got)
	}
	check(t, runtime.CPU.WriteRegister(cpu.RegisterR2, 1))
	_, err = runtime.handleStringBufferMethod("setLength", "(I)V")
	check(t, err)
	if got := runtime.stringBuffers[buffer]; got != "a" {
		t.Fatalf("setLength(1) left %q", got)
	}
}
