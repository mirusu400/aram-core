package skvm

import "testing"

// Hashtable keys that are boxed numbers compare by value. Keyed by reference,
// a lookup with a new Integer never matched and each put grew the table
// (issue #672).
func TestSKVMHashtableFindsBoxedKeysByValue(t *testing.T) {
	vm, err := New(map[string][]byte{"Game": syntheticClass(t)})
	check(t, err)
	table := vm.NewObject("java/util/Hashtable", nil)
	invokeTestNative(t, vm, "java/util/Hashtable", "<init>", "()V", table)
	integer := func(value int32) Value {
		return ReferenceValue(vm.NewObject("java/lang/Integer", &integerState{value: value}))
	}
	stored := ReferenceValue(vm.NewString("seven"))
	const put = "(Ljava/lang/Object;Ljava/lang/Object;)Ljava/lang/Object;"
	for round := 0; round < 100; round++ {
		invokeTestNative(t, vm, "java/util/Hashtable", "put", put, table, integer(7), stored)
	}
	size, err := invokeTestNative(t, vm, "java/util/Hashtable", "size", "()I", table).Int()
	check(t, err)
	if size != 1 {
		t.Fatalf("100 puts of the same Integer key left %d entries", size)
	}
	found, err := invokeTestNative(t, vm, "java/util/Hashtable", "get",
		"(Ljava/lang/Object;)Ljava/lang/Object;", table, integer(7)).Reference()
	check(t, err)
	want, _ := stored.Reference()
	if found != want {
		t.Fatalf("get(new Integer(7)) = %d, want %d", found, want)
	}
	missing, err := invokeTestNative(t, vm, "java/util/Hashtable", "get",
		"(Ljava/lang/Object;)Ljava/lang/Object;", table, integer(8)).Reference()
	check(t, err)
	if missing != 0 {
		t.Fatal("get(new Integer(8)) matched the entry for 7")
	}
}
