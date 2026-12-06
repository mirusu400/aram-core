package raptor

import (
	"context"
	"encoding/binary"
	"image"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guest"
	"github.com/mirusu400/aram-core/cpu"
)

func runRaptorFramebufferPixelsStub(t *testing.T, r *Runtime, handle uint32) (uint32, cpu.Result) {
	t.Helper()
	check(t, r.CPU.WriteRegister(cpu.RegisterR0, handle))
	check(t, r.CPU.WriteRegister(cpu.RegisterLR, guest.ReturnSentinel|1))
	result := r.CPU.Run(
		context.Background(),
		raptorFramebufferPixelsStub,
		cpu.ModeThumb,
		64,
	)
	value, err := r.CPU.ReadRegister(cpu.RegisterR0)
	check(t, err)
	return value, result
}

func TestRaptorFramebufferPixelsImportRunsValidDescriptorsInGuest(t *testing.T) {
	public := newPublicRuntime(t)
	public.Frame = image.NewRGBA(image.Rect(0, 0, 240, 320))
	runtime := &Runtime{
		CPU:             public.CPU,
		Public:          public,
		importSlotByKey: make(map[raptorImportKey]uint32),
	}
	stub, err := runtime.resolvedImportStub(raptorFramebufferPixelsImport)
	check(t, err)
	if stub != raptorFramebufferPixelsStub {
		t.Fatalf("resolved framebuffer helper = 0x%08x, want 0x%08x", stub, raptorFramebufferPixelsStub)
	}

	handle, err := public.EnsureScreenFramebuffer()
	check(t, err)
	screen := public.Framebuffers[handle]
	got, result := runRaptorFramebufferPixelsStub(t, runtime, handle)
	want := screen.Pixels
	if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != guest.ReturnSentinel+2 {
		t.Fatalf("screen helper stopped at %#v", result)
	}
	if got != want {
		t.Fatalf("screen helper pixels = 0x%08x, want 0x%08x", got, want)
	}

	pixels, err := public.Heap.Allocate(16, true)
	check(t, err)
	offscreen, err := public.Heap.Allocate(24, true)
	check(t, err)
	var descriptor [24]byte
	for index, value := range []uint32{pixels, 2, 2, 8, 32, 1} {
		binary.LittleEndian.PutUint32(descriptor[index*4:], value)
	}
	check(t, public.CPU.WriteMemory(offscreen, descriptor[:]))
	got, result = runRaptorFramebufferPixelsStub(t, runtime, offscreen)
	if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != guest.ReturnSentinel+2 {
		t.Fatalf("offscreen helper stopped at %#v", result)
	}
	if got != pixels {
		t.Fatalf("offscreen helper pixels = 0x%08x, want 0x%08x", got, pixels)
	}
}

func TestRaptorFramebufferPixelsImportFallsBackForRawPointers(t *testing.T) {
	public := newPublicRuntime(t)
	runtime := &Runtime{
		CPU:             public.CPU,
		Public:          public,
		importSlotByKey: make(map[raptorImportKey]uint32),
	}
	_, err := runtime.resolvedImportStub(raptorFramebufferPixelsImport)
	check(t, err)
	hostStub := raptorImportStubBase + runtime.importSlotByKey[raptorFramebufferPixelsImport]*4

	for _, handle := range []uint32{0, guest.HeapBase} {
		_, result := runRaptorFramebufferPixelsStub(t, runtime, handle)
		if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != hostStub+2 {
			t.Fatalf("fallback for 0x%08x stopped at %#v, want host stub 0x%08x", handle, result, hostStub)
		}
	}
}

func TestRaptorLegacyScreenOriginShiftsHelperPixels(t *testing.T) {
	public := newPublicRuntime(t)
	public.Frame = image.NewRGBA(image.Rect(0, 0, 240, 320))
	runtime := &Runtime{
		CPU:              public.CPU,
		Public:           public,
		screenOriginRows: raptorLegacyScreenOriginY,
		importSlotByKey:  make(map[raptorImportKey]uint32),
	}
	_, err := runtime.resolvedImportStub(raptorFramebufferPixelsImport)
	check(t, err)
	handle, err := public.EnsureScreenFramebuffer()
	check(t, err)
	screen := public.Framebuffers[handle]

	got, result := runRaptorFramebufferPixelsStub(t, runtime, handle)
	if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != guest.ReturnSentinel+2 {
		t.Fatalf("legacy screen helper stopped at %#v", result)
	}
	want := screen.Pixels + uint32(raptorLegacyScreenOriginY*screen.Width*screen.BitsPerPixel/8)
	if got != want {
		t.Fatalf("legacy screen helper pixels = 0x%08x, want 0x%08x", got, want)
	}
}

// A Clet that adds the handset's status strip to the raw pointer itself gets a
// pointer that many lines above the row the drawing calls call the first.
func TestRaptorScreenStripMovesOnlyTheRawPointerUp(t *testing.T) {
	public := newPublicRuntime(t)
	public.Frame = image.NewRGBA(image.Rect(0, 0, 240, 320))
	public.ScreenPixelGuardRows = raptorScreenGuardRows
	runtime := &Runtime{
		CPU:             public.CPU,
		Public:          public,
		screenStripRows: 24,
		importSlotByKey: make(map[raptorImportKey]uint32),
	}
	_, err := runtime.resolvedImportStub(raptorFramebufferPixelsImport)
	check(t, err)
	handle, err := public.EnsureScreenFramebuffer()
	check(t, err)
	screen := public.Framebuffers[handle]
	lineBytes := uint32(screen.Width * screen.BitsPerPixel / 8)
	want := screen.Pixels - 24*lineBytes

	got, result := runRaptorFramebufferPixelsStub(t, runtime, handle)
	if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != guest.ReturnSentinel+2 {
		t.Fatalf("strip screen helper stopped at %#v", result)
	}
	if got != want {
		t.Fatalf("strip screen helper pixels = 0x%08x, want 0x%08x", got, want)
	}
	pixels, height := raptorScreenGeometry(t, runtime, handle)
	if pixels != want || height != 320 {
		t.Fatalf("strip screen = 0x%08x, %d rows; want 0x%08x, 320 rows", pixels, height, want)
	}
	if public.ScreenDrawingOriginY != 0 {
		t.Fatalf("drawing origin = %d, want 0", public.ScreenDrawingOriginY)
	}

	// The lines above the first row are the screen's own guard rows, so a
	// write through the raw pointer stays inside the screen's allocation.
	check(t, public.CPU.WriteMemory(want, make([]byte, 24*lineBytes)))
}

func TestRaptorFramebufferPixelsHelperIsReinstalledWithSavedImportSlots(t *testing.T) {
	public := newPublicRuntime(t)
	runtime := &Runtime{CPU: public.CPU, Public: public}
	state := &SavedState{
		resolvedImports: map[raptorImportKey]uint64{raptorFramebufferPixelsImport: 7},
		importSlots:     []raptorImportKey{raptorFramebufferPixelsImport},
	}
	check(t, public.CPU.WriteMemory(raptorFramebufferPixelsStub, make([]byte, 0x44)))
	check(t, RestoreState(runtime, public.CPU, state))

	_, result := runRaptorFramebufferPixelsStub(t, runtime, 0)
	if result.Err != nil || result.Reason != cpu.StopBreakpoint || result.PC != raptorImportStubBase+2 {
		t.Fatalf("restored helper fallback stopped at %#v", result)
	}
}
