package skvm

import (
	"context"
	"errors"
	"testing"
)

// A length no handset heap could hold is OutOfMemoryError, which the title
// may catch. It used to be handed to the host allocator, 16 bytes an element
// (issue #682).
func TestArrayInstructionsThrowOutOfMemoryForOversizedLengths(t *testing.T) {
	// sipush 0x4000; sipush 0x4000; imul leaves 268,435,456 on the stack.
	huge := []byte{0x11, 0x40, 0x00, 0x11, 0x40, 0x00, 0x68}
	code := func(instruction ...byte) []byte {
		return append(append(append([]byte{}, huge...), instruction...), 0xbe, 0xac)
	}
	vm, err := New(map[string][]byte{"Probe": kwisTestClass(t, "Probe", "java/lang/Object",
		kwisTestMethod{name: "bytes", descriptor: "()I", maxLocals: 1, code: code(0xbc, 0x08)},
		kwisTestMethod{name: "objects", descriptor: "()I", maxLocals: 1, code: code(0xbd, 0x00, 0x04)},
		// bipush 100; newarray int; arraylength; ireturn
		kwisTestMethod{name: "small", descriptor: "()I", maxLocals: 1, code: []byte{0x10, 100, 0xbc, 0x0a, 0xbe, 0xac}},
	)})
	check(t, err)
	receiver := vm.NewObject("Probe", nil)
	for _, method := range []string{"bytes", "objects"} {
		_, _, err := vm.InvokeVirtual(context.Background(), receiver, method, "()I")
		var exception *thrown
		if !errors.As(err, &exception) || exception.class != "java/lang/OutOfMemoryError" {
			t.Fatalf("%s: error = %v, want OutOfMemoryError", method, err)
		}
	}
	value, returned, err := vm.InvokeVirtual(context.Background(), receiver, "small", "()I")
	check(t, err)
	length, err := value.Int()
	check(t, err)
	if !returned || length != 100 {
		t.Fatalf("small array length = %d, %v; want 100, true", length, returned)
	}
}

func TestArrayExceedsLimitCountsEveryDimension(t *testing.T) {
	for _, test := range []struct {
		sizes []int
		want  bool
	}{
		{[]int{0}, false},
		{[]int{maxArrayElements}, false},
		{[]int{maxArrayElements + 1}, true},
		{[]int{1 << 31 >> 1}, true},
		{[]int{240, 320}, false},
		{[]int{4096, 4096}, true},
		{[]int{2048, 4096}, false},
		{[]int{65536, 65536}, true},
		{[]int{0, 1 << 30}, false},
		{[]int{2, 3, maxArrayElements}, true},
		{[]int{1000, 0, 1 << 30}, false},
		{[]int{maxArrayElements, 0}, true},
	} {
		if got := arrayExceedsLimit(test.sizes...); got != test.want {
			t.Errorf("arrayExceedsLimit(%v) = %v, want %v", test.sizes, got, test.want)
		}
	}
}
