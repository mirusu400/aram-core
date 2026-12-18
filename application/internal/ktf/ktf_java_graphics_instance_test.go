package ktf

import "testing"

// A text draw names its Graphics object, so finding the object for a state
// must not depend on a search of the whole table (issue #686).
func TestGraphicsInstanceOfTrustsAKnownInstanceThatMatches(t *testing.T) {
	first, second, absent := &ktfGraphics{}, &ktfGraphics{}, &ktfGraphics{}
	runtime := &Runtime{Graphics: map[uint32]*ktfGraphics{
		0x1000: first,
		0x2000: second,
		// Two objects over one state: the search alone could answer either.
		0x3000: second,
	}}
	for _, test := range []struct {
		name  string
		state *ktfGraphics
		known uint32
		want  []uint32
	}{
		{"known and matching", first, 0x1000, []uint32{0x1000}},
		{"known picks between aliases", second, 0x3000, []uint32{0x3000}},
		{"known but stale", first, 0x2000, []uint32{0x1000}},
		{"not known", first, 0, []uint32{0x1000}},
		{"not known, aliased", second, 0, []uint32{0x2000, 0x3000}},
		{"unregistered state", absent, 0x1000, []uint32{0}},
	} {
		got := runtime.graphicsInstanceOf(test.state, test.known)
		matched := false
		for _, want := range test.want {
			matched = matched || got == want
		}
		if !matched {
			t.Errorf("%s: instance = 0x%x, want one of %#x", test.name, got, test.want)
		}
	}
}

func BenchmarkGraphicsInstanceOf(b *testing.B) {
	runtime := &Runtime{Graphics: make(map[uint32]*ktfGraphics)}
	for index := uint32(1); index <= 4096; index++ {
		runtime.Graphics[index*16] = &ktfGraphics{}
	}
	const instance = 4096 * 16
	state := runtime.Graphics[instance]
	b.Run("known", func(b *testing.B) {
		for b.Loop() {
			if runtime.graphicsInstanceOf(state, instance) != instance {
				b.Fatal("wrong instance")
			}
		}
	})
	b.Run("searched", func(b *testing.B) {
		for b.Loop() {
			if runtime.graphicsInstanceOf(state, 0) != instance {
				b.Fatal("wrong instance")
			}
		}
	})
}
