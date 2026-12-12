package skvm

import (
	"testing"
	"time"
)

func TestGCRetainsFocusedTextField(t *testing.T) {
	vm, err := New(nil)
	check(t, err)
	field := vm.NewObject("com/xce/lcdui/XTextField", nil)
	invokeTestNative(t, vm, "com/xce/lcdui/XTextField", "<init>", "(Ljava/lang/String;IILjavax/microedition/lcdui/Canvas;)V", field, ReferenceValue(vm.NewString("")), IntValue(6), IntValue(0), ReferenceValue(0))
	invokeTestNative(t, vm, "com/xce/lcdui/XTextField", "setFocus", "(Z)V", field, IntValue(1))
	_, err = vm.MarshalBinary()
	check(t, err)
	invokeTestNative(t, vm, "java/lang/System", "gc", "()V", 0)
	_, state, err := vm.xceTextHandler()
	check(t, err)
	if state.component != field {
		t.Fatalf("focus = %d, want %d", state.component, field)
	}
	if _, ok := vm.Object(field); !ok {
		t.Errorf("field %d was collected", field)
	}
	_, err = vm.MarshalBinary()
	check(t, err)
}

func TestGCRetainsThreadWaitObject(t *testing.T) {
	vm, err := New(map[string][]byte{"Worker": syntheticThreadClassWithInitializer(t, false)})
	check(t, err)
	obj := vm.NewObject("java/lang/Object", nil)
	worker, err := vm.allocateObject("Worker")
	check(t, err)
	thread := vm.NewObject("java/lang/Thread", nil)
	invokeTestNative(t, vm, "java/lang/Thread", "<init>", "(Ljava/lang/Runnable;)V", thread, ReferenceValue(worker))
	invokeTestNative(t, vm, "java/lang/Thread", "start", "()V", thread)
	state, err := vm.thread(thread)
	check(t, err)
	state.waitingOn = obj
	state.wakeAt = time.Duration(^uint64(0) >> 1)
	_, err = vm.MarshalBinary()
	check(t, err)
	invokeTestNative(t, vm, "java/lang/System", "gc", "()V", 0)
	if _, ok := vm.Object(obj); !ok {
		t.Errorf("wait object %d was collected", obj)
	}
	_, err = vm.MarshalBinary()
	check(t, err)
}

func TestGCRetainsBlockedAudioClip(t *testing.T) {
	vm, clip, ref := newAudioWorkerVM(t)
	worker := vm.NewObject("Worker", nil)
	thread := vm.NewObject("java/lang/Thread", nil)
	invokeTestNative(t, vm, "java/lang/Thread", "<init>", "(Ljava/lang/Runnable;)V", thread, ReferenceValue(worker))
	invokeTestNative(t, vm, "java/lang/Thread", "start", "()V", thread)
	vm.classes["Worker"].static[fieldStorageKey("Worker", "clip", "Lcom/skt/m/AudioClip;")] = ReferenceValue(0)
	_, err := vm.MarshalBinary()
	check(t, err)
	invokeTestNative(t, vm, "java/lang/System", "gc", "()V", 0)
	if _, ok := vm.Object(ref); !ok {
		t.Errorf("audio clip %d was collected (service %v)", ref, clip.clip)
	}
	_, err = vm.MarshalBinary()
	check(t, err)
}
