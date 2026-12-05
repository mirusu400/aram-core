package pxo

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mirusu400/aram-core/cpu/interpreter"
)

func TestHostTracksHandlersPropertiesAndMenu(t *testing.T) {
	backend := interpreter.New()
	defer backend.Close()
	host := NewHost(backend)
	runtime := &Runtime{CPU: backend}

	dispatch := func(call Call) uint32 {
		t.Helper()
		value, err := host.Dispatch(context.Background(), runtime, call)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	dispatch(Call{Group: 0x40, Ordinal: 0x145, Args: []uint32{2, 0x1235}})
	if got := host.Handler(2); got != 0x1235 {
		t.Fatalf("handler 2 = %#x, want %#x", got, 0x1235)
	}
	dispatch(Call{Group: 0x40, Ordinal: 0x141, Args: []uint32{2}})
	if got := host.Active(); got != 2 {
		t.Fatalf("active handler = %d, want 2", got)
	}
	dispatch(Call{Group: 0x48, Ordinal: 0x32a, Args: []uint32{0x9d, 1}})
	if got := dispatch(Call{Group: 0x48, Ordinal: 0x2e2, Args: []uint32{0x9d}}); got != 1 {
		t.Fatalf("property 0x9d = %d, want 1", got)
	}
	dispatch(Call{Group: 0x44, Ordinal: 0x110, Args: []uint32{0, 0, 0, 0x8002}})
	dispatch(Call{Group: 0x44, Ordinal: 0x110, Args: []uint32{0, 0, 0, 0x8003}})
	dispatch(Call{Group: 0x44, Ordinal: 0x5f, Args: []uint32{0, 3}})
	if got := dispatch(Call{Group: 0x44, Ordinal: 0x127}); got != 1 {
		t.Fatalf("menu selection = %d, want 1", got)
	}
	dispatch(Call{Group: 0x44, Ordinal: 0x5f, Args: []uint32{0, 2}})
	if got := host.Selection(); got != 0 {
		t.Fatalf("menu selection = %d, want 0", got)
	}
}

func TestHostRecordsHandsetMenu(t *testing.T) {
	backend := interpreter.New()
	defer backend.Close()
	host := NewHost(backend)
	runtime := &Runtime{CPU: backend}
	dispatch := func(call Call) {
		t.Helper()
		if _, err := host.Dispatch(context.Background(), runtime, call); err != nil {
			t.Fatal(err)
		}
	}
	text := func(value string) uint32 {
		t.Helper()
		address, err := host.Dispatch(context.Background(), runtime, Call{Group: 0x48, Ordinal: 0x165, Args: []uint32{uint32(len(value))}})
		if err != nil {
			t.Fatal(err)
		}
		if err := backend.WriteMemory(address, []byte(value)); err != nil {
			t.Fatal(err)
		}
		return address
	}
	// Local-language segments are synthetic non-ASCII bytes.
	title := text("\xb0\xa1\x00Games\x00")
	first := text("\xb0\xa2\x00First\x00")
	second := text("Second\x00")
	localOnly := text("\xb0\xa3\x00\xb0\xa4\x00")
	unterminated := text(strings.Repeat("L", 2*maxHandsetText))

	dispatch(Call{Group: 0x44, Ordinal: 0x49, Args: []uint32{0x100}})
	dispatch(Call{Group: 0x44, Ordinal: 0xda, Args: []uint32{0x100, title}})
	for index, label := range []uint32{first, second, localOnly, unterminated} {
		dispatch(Call{Group: 0x44, Ordinal: 0x110, Args: []uint32{0, label, 0, 0x8002 + uint32(index)}})
	}
	gotTitle, items, selection := host.Menu()
	want := []MenuItem{{"First", 0x8002}, {"Second", 0x8003}, {"", 0x8004}, {"", 0x8005}}
	if gotTitle != "Games" || selection != 0 || !slices.Equal(items, want) {
		t.Fatalf("menu = (%q, %+v, %d), want (%q, %+v, 0)", gotTitle, items, selection, "Games", want)
	}

	for _, step := range []struct {
		code     uint32
		consumed bool
		want     uint32
	}{
		{code: 2, consumed: true, want: 3},
		{code: 3, consumed: true, want: 0},
		{code: 1, consumed: true, want: 1},
		{code: 0, consumed: true, want: 0},
		{code: '1', want: 0},
	} {
		if consumed := host.MenuKey(step.code); consumed != step.consumed || host.Selection() != step.want {
			t.Fatalf("menu key %#x = (consumed %t, selection %d), want (%t, %d)",
				step.code, consumed, host.Selection(), step.consumed, step.want)
		}
	}

	dispatch(Call{Group: 0x44, Ordinal: 0x49, Args: []uint32{0x100}})
	if gotTitle, items, _ := host.Menu(); gotTitle != "" || len(items) != 0 {
		t.Fatalf("recreated menu kept (%q, %+v)", gotTitle, items)
	}
	if host.MenuKey(3) {
		t.Fatal("empty menu consumed a navigation key")
	}
}

func TestHostMapsWorkMemoryAndFramebuffer(t *testing.T) {
	backend := interpreter.New()
	defer backend.Close()
	host := NewHost(backend)
	runtime := &Runtime{CPU: backend}

	first, err := host.Dispatch(context.Background(), runtime, Call{Group: 0x48, Ordinal: 0x165, Args: []uint32{5}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := host.Dispatch(context.Background(), runtime, Call{Group: 0x48, Ordinal: 0x165, Args: []uint32{9}})
	if err != nil {
		t.Fatal(err)
	}
	if first != GuestHeapBase || second != GuestHeapBase+8 {
		t.Fatalf("allocations = (%#x, %#x), want (%#x, %#x)", first, second, GuestHeapBase, GuestHeapBase+8)
	}
	framebuffer, err := host.Dispatch(context.Background(), runtime, Call{Group: 0x40, Ordinal: 0xc0})
	if err != nil {
		t.Fatal(err)
	}
	if framebuffer != FramebufferBase || !host.FramebufferMapped() {
		t.Fatalf("framebuffer = %#x mapped=%t", framebuffer, host.FramebufferMapped())
	}
	if err := backend.WriteMemory(framebuffer+FramebufferByteSize-1, []byte{0x7f}); err != nil {
		t.Fatalf("write last framebuffer byte: %v", err)
	}
}

// A request the work memory has no room for is answered with NULL, not with
// a host error that ends the session (issue #674).
func TestHostAnswersNULLWhenWorkMemoryIsSpent(t *testing.T) {
	backend := interpreter.New()
	defer backend.Close()
	host := NewHost(backend)
	runtime := &Runtime{CPU: backend}
	allocate := func(size uint32) uint32 {
		t.Helper()
		address, err := host.Dispatch(context.Background(), runtime, Call{Group: 0x48, Ordinal: 0x165, Args: []uint32{size}})
		if err != nil {
			t.Fatalf("allocating %d bytes ended with a host error: %v", size, err)
		}
		return address
	}
	if allocate(GuestHeapSize-8) == 0 {
		t.Fatal("a request that fits was refused")
	}
	if got := allocate(64); got != 0 {
		t.Fatalf("a request past the arena = %#x, want NULL", got)
	}
	if allocate(8) == 0 {
		t.Fatal("the last 8 bytes were refused after an oversized request")
	}
}
