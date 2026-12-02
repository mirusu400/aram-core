package wipi

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
)

func TestCreateImageKeepsPartiallyDecodedSourceForLaterImages(t *testing.T) {
	runtime := newPublicRuntime(t)
	encode := func(c color.RGBA) []byte {
		img := image.NewRGBA(image.Rect(0, 0, 1, 1))
		img.SetRGBA(0, 0, c)
		var out bytes.Buffer
		check(t, png.Encode(&out, img))
		return out.Bytes()
	}
	first := encode(color.RGBA{R: 0xff, A: 0xff})
	second := encode(color.RGBA{B: 0xff, A: 0xff})
	buffer, err := runtime.Heap.Allocate(uint32(len(first)+len(second)), false)
	check(t, err)
	check(t, runtime.CPU.WriteMemory(buffer, append(first, second...)))
	output, err := runtime.Heap.Allocate(4, true)
	check(t, err)
	for _, part := range []struct{ offset, length int }{{0, len(first)}, {len(first), len(second)}} {
		result := dispatchPublicAPI(t, runtime, "MC_grpCreateImage", output, buffer, uint32(part.offset), uint32(part.length))
		if result.Low != uint32(guest.WIPIImageDone) {
			t.Fatalf("image at offset %d: result %d", part.offset, int32(result.Low))
		}
		if _, ok := runtime.Heap.Allocations[buffer]; !ok {
			t.Fatalf("source released after partial decode at offset %d", part.offset)
		}
		handle, err := runtime.ReadU32(output)
		check(t, err)
		if handle == 0 {
			t.Fatalf("image at offset %d has no handle", part.offset)
		}
		check(t, runtime.destroyImage(handle))
	}
	if !runtime.Heap.Release(buffer) {
		t.Fatal("caller could not release its shared source buffer")
	}
}

func TestCreateStillImageUsesRequestedCAllocationSize(t *testing.T) {
	var pngData bytes.Buffer
	check(t, png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 1))))
	// Resource padding lets the same PNG exercise both sides of an eight-byte boundary.
	aligned := uint32((pngData.Len() + 7) &^ 7)
	r := newPublicRuntime(t)
	output, err := r.Heap.Allocate(4, true)
	check(t, err)
	for _, tc := range []struct {
		size, length uint32
		whole        bool
	}{
		{aligned, aligned, true},
		{aligned + 1, aligned + 1, true},
		{aligned + 1, aligned, false},
		{aligned + 2, aligned + 1, false},
	} {
		source := dispatchPublicAPI(t, r, "MC_knlCalloc", tc.size).Low
		check(t, r.CPU.WriteMemory(source, pngData.Bytes()))
		var state bytes.Buffer
		check(t, WriteState(r, r.CPU, guest.NewStateWriter(&state)))
		decoder := guest.StateDecoder{Reader: bytes.NewReader(state.Bytes())}
		saved, err := ParseState(r, &decoder)
		check(t, err)
		dispatchPublicAPI(t, r, "MC_knlFree", source)
		check(t, r.RestoreState(saved))
		status := dispatchPublicAPI(t, r, "MC_grpCreateImage", output, source, 0, tc.length)
		if status.Low != uint32(guest.WIPIImageDone) {
			t.Fatalf("create image returned %d", int32(status.Low))
		}
		handle, err := r.ReadU32(output)
		check(t, err)
		dispatchPublicAPI(t, r, "MC_grpDestroyImage", handle)
		if _, live := r.Heap.Allocations[source]; live == tc.whole {
			t.Fatalf("size %d, decoded %d: source still allocated = %t", tc.size, tc.length, live)
		}
		if !tc.whole {
			dispatchPublicAPI(t, r, "MC_knlFree", source)
		}
	}
}
