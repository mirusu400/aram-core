package ktf

import (
	"context"
	"testing"

	"github.com/mirusu400/aram-core/cpu"
)

// declareJavaInterfaces marks a class as implementing the given interfaces,
// the way a title's own class records do: descriptor word 4 points at the
// list and the high half of word 7 counts it.
func declareJavaInterfaces(t *testing.T, r *Runtime, class uint32, interfaces ...uint32) {
	t.Helper()
	list := allocWords(t, r, uint32(len(interfaces)))
	check(t, r.writeWords(list, interfaces))
	descriptor := readWords(t, r, class, 5)[2]
	words := readWords(t, r, descriptor, 9)
	words[4] = list
	words[7] = words[7]&0xffff | uint32(len(interfaces))<<16
	check(t, r.writeWords(descriptor, words))
}

func markJavaInterface(t *testing.T, r *Runtime, class uint32) {
	t.Helper()
	descriptor := readWords(t, r, class, 5)[2]
	words := readWords(t, r, descriptor, 9)
	words[7] |= ktfJavaClassInterface
	check(t, r.writeWords(descriptor, words))
}

// The handset finds an interface in the lists of the class and of each of
// its ancestors, through super-interfaces. Only the parent chain was walked
// here, so `x instanceof SomeInterface` was false for every implementor.
func TestKTFJavaAssignableFindsInterfaces(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	base := ensureClass(t, r, "title/Base")
	derived := ensureClass(t, r, "title/Derived")
	other := ensureClass(t, r, "title/Other")
	shape := ensureClass(t, r, "title/Shape")
	drawable := ensureClass(t, r, "title/Drawable")
	unrelated := ensureClass(t, r, "title/Unrelated")
	for _, class := range []uint32{shape, drawable, unrelated} {
		markJavaInterface(t, r, class)
	}
	// Derived extends Base; Base implements Drawable; Drawable extends Shape.
	descriptor := readWords(t, r, derived, 5)[2]
	words := readWords(t, r, descriptor, 9)
	words[2] = base
	check(t, r.writeWords(descriptor, words))
	declareJavaInterfaces(t, r, base, drawable)
	declareJavaInterfaces(t, r, drawable, shape)

	for _, test := range []struct {
		name           string
		target, source uint32
		want           bool
	}{
		{"own interface", drawable, base, true},
		{"inherited interface", drawable, derived, true},
		{"super-interface", shape, derived, true},
		{"interface it does not implement", unrelated, derived, false},
		{"class that implements nothing", drawable, other, false},
		{"parent class", base, derived, true},
		{"child class", derived, base, false},
	} {
		got, err := r.javaClassAssignable(test.target, test.source)
		check(t, err)
		if got != test.want {
			t.Errorf("%s: assignable = %t, want %t", test.name, got, test.want)
		}
	}
}

// Two array classes are compared by element type, as on the handset.
func TestKTFJavaArrayAssignableComparesElements(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	ensureClass(t, r, "java/lang/Object")
	ensureClass(t, r, "java/lang/String")
	ensureClass(t, r, "org/kwis/msp/lcdui/Card")
	for _, test := range []struct {
		target, source string
		want           bool
	}{
		{"java/lang/Object", "[I", true},
		{"org/kwis/msp/lcdui/Graphics", "[I", false},
		{"[I", "[I", true},
		{"[B", "[I", false},
		{"[Ljava/lang/Object;", "[I", false},
		{"[Ljava/lang/Object;", "[[I", true},
		{"[Ljava/lang/Object;", "[Ljava/lang/String;", true},
		{"[Ljava/lang/String;", "[Ljava/lang/Object;", false},
		{"[Ljava/lang/String;", "[Lorg/kwis/msp/lcdui/Card;", false},
		{"[[I", "[I", false},
		{"[[I", "[[I", true},
		{"[[B", "[[I", false},
	} {
		got, err := r.javaArrayAssignable(test.target, test.source, 0)
		check(t, err)
		if got != test.want {
			t.Errorf("%s <- %s: assignable = %t, want %t", test.target, test.source, got, test.want)
		}
	}
}

// Titles cast the stream of a bundled resource to ByteArrayInputStream. With
// casts really checked, a plain InputStream there is a ClassCastException.
func TestKTFResourceStreamIsAByteArrayInputStream(t *testing.T) {
	r := newTestRuntime(t)
	r.JvmContext = allocWords(t, r, 3+128)
	r.Pkg.Resources = map[string][]byte{"data.bin": {1, 2, 3}}
	object, err := r.javaClassObject(ensureClass(t, r, "java/lang/Object"))
	check(t, err)
	check(t, r.CPU.WriteRegister(cpu.RegisterR1, object))
	check(t, r.CPU.WriteRegister(cpu.RegisterR2, newJavaString(t, r, "/data.bin")))
	stream, err := r.handleClassMethod(
		context.Background(),
		"getResourceAsStream",
		"(Ljava/lang/String;)Ljava/io/InputStream;",
	)
	check(t, err)
	if stream == 0 {
		t.Fatal("the bundled resource was not found")
	}
	class := readWords(t, r, stream, 2)[1]
	for _, name := range []string{"java/io/ByteArrayInputStream", "java/io/InputStream"} {
		assignable, err := r.javaClassAssignable(ensureClass(t, r, name), class)
		check(t, err)
		if !assignable {
			t.Errorf("the resource stream is not a %s", name)
		}
	}
	if r.inputStreams[stream] == nil || len(r.inputStreams[stream].data) != 3 {
		t.Fatal("the resource stream lost its bytes")
	}
}
