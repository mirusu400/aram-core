package ktf

import (
	"context"
	"image"
	"runtime/debug"
	"testing"
)

// A container can be handed one of its own ancestors, or itself, as a child.
// Showing or hiding it must still finish: recursing round the loop runs the
// host stack out, which ends the process rather than the title (issue #688).
func TestKTFLWCShowAndHideFinishOnAComponentCycle(t *testing.T) {
	// A regression recurses to the stack limit. Keep that small, so it fails
	// at once and not after a gigabyte of stack.
	defer debug.SetMaxStack(debug.SetMaxStack(32 << 20))

	runtime := newTestRuntime(t)
	runtime.JvmContext = allocWords(t, runtime, 3+128)
	outer := newHostObject(t, runtime, "org/kwis/msp/lwc/FormComponent")
	inner := newHostObject(t, runtime, "org/kwis/msp/lwc/FormComponent")
	leaf := newHostObject(t, runtime, "org/kwis/msp/lwc/ButtonComponent")
	own := newHostObject(t, runtime, "org/kwis/msp/lwc/FormComponent")

	call := func(instance uint32, name, descriptor string, arguments ...uint32) {
		t.Helper()
		_, err := runtime.handleLWCMethod(
			context.Background(),
			"org/kwis/msp/lwc/FormComponent",
			name,
			descriptor,
			append([]uint32{0, instance}, arguments...),
		)
		check(t, err)
	}
	const add = "(Lorg/kwis/msp/lwc/Component;)I"
	call(outer, "addComponent", add, inner)
	call(inner, "addComponent", add, leaf)
	call(inner, "addComponent", add, outer) // outer -> inner -> outer
	call(own, "addComponent", add, own)     // own -> own

	for _, shown := range []bool{false, true} {
		name := "hide"
		if shown {
			name = "show"
		}
		call(outer, name, "()V")
		call(own, name, "()V")
		for label, instance := range map[string]uint32{
			"outer": outer, "inner": inner, "leaf": leaf, "own": own,
		} {
			if got := runtime.lwcComponent(instance).shown; got != shown {
				t.Errorf("after %s: %s.shown = %v", name, label, got)
			}
		}
	}

	// The walks that already kept track of their path still end too.
	runtime.lwcIsShown(leaf)
	runtime.lwcCard(leaf)
	runtime.lwcScreenPosition(leaf)
	graphics := newHostObject(t, runtime, "org/kwis/msp/lcdui/Graphics")
	runtime.Graphics[graphics] = &ktfGraphics{
		Target: image.NewRGBA(image.Rect(0, 0, 32, 32)),
		clip:   image.Rect(0, 0, 32, 32),
	}
	check(t, runtime.paintLWCTree(outer, graphics))
}
