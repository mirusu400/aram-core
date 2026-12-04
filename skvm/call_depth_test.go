package skvm

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
)

// deepRecursionClass is a hand-assembled class:
//
//	static int run()   { return run(); }
//	static int guard() { try { return run(); } catch (StackOverflowError e) { return 99; } }
func deepRecursionClass() []byte {
	var b bytes.Buffer
	u2 := func(values ...uint16) {
		for _, value := range values {
			_ = binary.Write(&b, binary.BigEndian, value)
		}
	}
	u4 := func(value uint32) { _ = binary.Write(&b, binary.BigEndian, value) }
	utf := func(text string) { b.WriteByte(constantUTF8); u2(uint16(len(text))); b.WriteString(text) }
	class := func(name uint16) { b.WriteByte(constantClass); u2(name) }
	u4(0xcafebabe)
	u2(3, 45, 13)
	utf("Deep")
	class(1) // 2
	utf("java/lang/Object")
	class(3) // 4
	utf("run")
	utf("()I")
	utf("Code") // 7
	b.WriteByte(constantNameAndType)
	u2(5, 6) // 8
	b.WriteByte(constantMethodref)
	u2(2, 8) // 9
	utf("guard")
	utf("java/lang/StackOverflowError")
	class(11) // 12
	u2(0x21, 2, 4, 0, 0, 2)
	method := func(name uint16, code []byte, handler bool) {
		u2(0x0009, name, 6, 1, 7)
		length := 12 + len(code)
		if handler {
			length += 8
		}
		u4(uint32(length))
		u2(1, 0)
		u4(uint32(len(code)))
		b.Write(code)
		if handler {
			u2(1, 0, 4, 4, 12)
		} else {
			u2(0)
		}
		u2(0)
	}
	method(5, []byte{0xb8, 0, 9, 0xac}, false)
	method(10, []byte{0xb8, 0, 9, 0xac, 0x57, 0x10, 99, 0xac}, true)
	u2(0)
	return b.Bytes()
}

// Runaway recursion must surface as a catchable StackOverflowError, not grow
// the host stack until the process dies (issue #663).
func TestRunawayRecursionThrowsStackOverflowError(t *testing.T) {
	vm, err := New(map[string][]byte{"Deep": deepRecursionClass()})
	check(t, err)
	value, has, err := vm.InvokeStatic(context.Background(), "Deep", "guard", "()I")
	check(t, err)
	got, err := value.Int()
	check(t, err)
	if !has || got != 99 {
		t.Fatalf("guard() = %d (has=%v), want the handler's 99", got, has)
	}
	if len(vm.frames) != 0 {
		t.Fatalf("%d frames left after unwinding", len(vm.frames))
	}

	_, _, err = vm.InvokeStatic(context.Background(), "Deep", "run", "()I")
	var exception *thrown
	if !AsThrown(err, &exception) || exception.class != "java/lang/StackOverflowError" {
		t.Fatalf("uncaught recursion returned %v, want StackOverflowError", err)
	}
}
