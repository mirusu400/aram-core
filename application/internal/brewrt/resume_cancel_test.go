package brewrt

import (
	"context"
	"encoding/binary"
	"testing"
)

// resumeRuntime loads a callback that resumes an AEECallback through
// ISHELL_Resume and, when cancel is set, cancels it the way CALLBACK_Cancel
// does: by calling the pfnCancel the shell stored in the callback.
func resumeRuntime(t *testing.T, cancel bool) (*Runtime, uint32) {
	t.Helper()
	callback := outputAddr + 0x40
	module := make([]byte, 0x60)
	instructions := []uint32{
		0xe92d4010, // push {r4, lr}
		0xe59f1020, // ldr r1, [pc, #32]: AEECallback
		0xe59f0020, // ldr r0, [pc, #32]: shell
		0xe59f4020, // ldr r4, [pc, #32]: Resume
		0xe12fff34, // blx r4
		0xe59f0010, // ldr r0, [pc, #16]: AEECallback
		0xe5904008, // ldr r4, [r0, #8]: pfnCancel
		0xe3540000, // cmp r4, #0
		0x112fff34, // blxne r4
		0xe8bd4010, // pop {r4, lr}
		0xe12fff1e, // bx lr
		callback,
		shellObject,
		shellMethodTrapBase + 36*2 | 1,
	}
	if !cancel {
		for index := 5; index <= 8; index++ {
			instructions[index] = 0xe1a00000 // nop
		}
	}
	for index, instruction := range instructions {
		binary.LittleEndian.PutUint32(module[index*4:], instruction)
	}
	for index, instruction := range []uint32{
		0xe5901000, // ldr r1, [r0]
		0xe2811001, // add r1, r1, #1
		0xe5801000, // str r1, [r0]
		0xe12fff1e, // bx lr
	} {
		binary.LittleEndian.PutUint32(module[0x40+index*4:], instruction)
	}
	runtime, err := New(Package{Module: module})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close() })
	var record [24]byte
	binary.LittleEndian.PutUint32(record[16:], moduleBase+0x40)
	binary.LittleEndian.PutUint32(record[20:], outputAddr)
	if err := runtime.cpu.WriteMemory(callback, record[:]); err != nil {
		t.Fatal(err)
	}
	runtime.timers = []brewCallback{{function: moduleBase}}
	return runtime, callback
}

func resumeCancelRegistration(t *testing.T, runtime *Runtime, callback uint32) [2]uint32 {
	t.Helper()
	var encoded [8]byte
	if err := runtime.cpu.ReadMemory(callback+8, encoded[:]); err != nil {
		t.Fatal(err)
	}
	return [2]uint32{binary.LittleEndian.Uint32(encoded[:4]), binary.LittleEndian.Uint32(encoded[4:])}
}

func TestResumedCallbackRunsOnceAndClearsItsCancel(t *testing.T) {
	runtime, callback := resumeRuntime(t, false)
	for range 2 {
		if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
	}
	if got := callbackCount(t, runtime); got != 1 || len(runtime.timers) != 0 {
		t.Fatalf("resumed callback count=%d pending=%d", got, len(runtime.timers))
	}
	if got := resumeCancelRegistration(t, runtime, callback); got != [2]uint32{} {
		t.Fatalf("dispatched callback keeps cancel registration %#x", got)
	}
}

// A game that frees the object owning a resumed callback cancels it first.
// The shell must dequeue it, or the stale callback runs on freed memory.
func TestCanceledResumedCallbackDoesNotRun(t *testing.T) {
	runtime, callback := resumeRuntime(t, true)
	for range 2 {
		if err := runtime.RunCallbacks(context.Background(), 0); err != nil {
			t.Fatal(err)
		}
	}
	if got := callbackCount(t, runtime); got != 0 || len(runtime.timers) != 0 {
		t.Fatalf("canceled callback count=%d pending=%d", got, len(runtime.timers))
	}
	if got := resumeCancelRegistration(t, runtime, callback); got != [2]uint32{} {
		t.Fatalf("canceled callback keeps cancel registration %#x", got)
	}
}
