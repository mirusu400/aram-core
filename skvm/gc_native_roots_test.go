package skvm

import (
	"context"
	"testing"
)

// A native method's receiver and arguments are off the Java stack while it
// runs. A collection inside it must not free them (issue #672).
func TestSKVMCollectionInsideANativeKeepsItsArguments(t *testing.T) {
	vm, err := New(map[string][]byte{"Game": syntheticClass(t)})
	check(t, err)
	receiver := vm.NewObject("java/lang/Object", nil)
	argument := vm.NewString("argument")
	native := func(_ context.Context, vm *VM, receiver uint32, args []Value) (Value, bool, error) {
		if err := vm.collectGarbage(); err != nil {
			return Value{}, false, err
		}
		if _, live := vm.Object(receiver); !live {
			t.Error("the collection freed the native's receiver")
		}
		reference, _ := args[0].Reference()
		if _, live := vm.Object(reference); !live {
			t.Error("the collection freed the native's argument")
		}
		return Value{}, false, nil
	}
	if _, _, err := vm.callNative(context.Background(), native, receiver, []Value{ReferenceValue(argument)}); err != nil {
		t.Fatal(err)
	}
	if len(vm.nativeRoots) != 0 {
		t.Fatal("native roots were left held after the call")
	}
	check(t, vm.collectGarbage())
	if _, live := vm.Object(argument); live {
		t.Fatal("the argument outlived the native that held it")
	}
}
