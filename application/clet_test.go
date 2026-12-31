package application

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/mirusu400/aram-core/application/internal/guest"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/debugkit"
	"github.com/mirusu400/aram-core/loader"
	"github.com/mirusu400/aram-core/loader/daf"
	"github.com/mirusu400/aram-core/loader/daf/daftest"
)

// syntheticClet is an ARM Clet that exercises what a native SKT WIPI-C title
// needs from its platform. Its data, from the import pointer:
//
//	+0x08  screen framebuffer handle
//	+0x0c  memory ID returned by MC_knlCalloc
//	+0x10  parameter the timer callback received
//	+0x14  type of the last event
//	+0x18  key of the last event
//	+0x20  the timer
func syntheticClet() []byte {
	text := daftest.Words(
		// startClet
		0xe92d4030, // push {r4, r5, lr}
		0xe59f40d4, // ldr r4, =import pointer
		0xe5945000, // ldr r5, [r4]            ; import root
		0xe5950004, // ldr r0, [r5, #4]        ; MC_GRP
		0xe5901008, // ldr r1, [r0, #8]        ; MC_grpGetScreenFrameBuffer
		0xe3a00000, // mov r0, #0
		0xe12fff31, // blx r1
		0xe5840008, // str r0, [r4, #8]
		0xe5901000, // ldr r1, [r0]            ; descriptor
		0xe5912010, // ldr r2, [r1, #16]       ; pixel memory ID
		0xe5922000, // ldr r2, [r2]            ; pixels
		0xe3a03b3e, // mov r3, #0xf800         ; red in RGB565
		0xe1c230b0, // strh r3, [r2]
		0xe5950004, // ldr r0, [r5, #4]
		0xe590c054, // ldr r12, [r0, #0x54]    ; MC_grpFlushLcd
		0xe24dd008, // sub sp, sp, #8
		0xe3a000f0, // mov r0, #240
		0xe58d0000, // str r0, [sp]
		0xe3a00d05, // mov r0, #320
		0xe58d0004, // str r0, [sp, #4]
		0xe3a00000, // mov r0, #0
		0xe5941008, // ldr r1, [r4, #8]
		0xe3a02000, // mov r2, #0
		0xe3a03000, // mov r3, #0
		0xe12fff3c, // blx r12
		0xe28dd008, // add sp, sp, #8
		0xe5950000, // ldr r0, [r5]            ; MC_KNL
		0xe5901054, // ldr r1, [r0, #0x54]     ; MC_knlCalloc
		0xe3a00010, // mov r0, #16
		0xe12fff31, // blx r1
		0xe584000c, // str r0, [r4, #12]
		0xe5901000, // ldr r1, [r0]            ; MC_GETDPTR
		0xe3a02034, // mov r2, #0x34
		0xe5812000, // str r2, [r1]
		0xe5950000, // ldr r0, [r5]
		0xe5902064, // ldr r2, [r0, #0x64]     ; MC_knlDefTimer
		0xe2840020, // add r0, r4, #0x20
		0xe59f1048, // ldr r1, =timer callback
		0xe12fff32, // blx r2
		0xe5950000, // ldr r0, [r5]
		0xe590c0b4, // ldr r12, [r0, #0xb4]    ; timer arm, timeout in r1:r2
		0xe2840020, // add r0, r4, #0x20
		0xe3a01032, // mov r1, #50
		0xe3a02000, // mov r2, #0
		0xe3a03007, // mov r3, #7
		0xe12fff3c, // blx r12
		0xe3a00000, // mov r0, #0
		0xe8bd8030, // pop {r4, r5, pc}
		// timer callback (0xc0)
		0xe59f2020, // ldr r2, =import pointer
		0xe5821010, // str r1, [r2, #0x10]
		0xe12fff1e, // bx lr
		// handleCletEvent (0xcc)
		0xe59f3018, // ldr r3, =import pointer
		0xe5830014, // str r0, [r3, #0x14]
		0xe5831018, // str r1, [r3, #0x18]
		0xe12fff1e, // bx lr
		// pauseClet, resumeClet, destroyClet, paintClet (0xdc)
		0xe12fff1e, // bx lr
		daf.LinkedDataBase,
		0x000000c0,
		daf.LinkedDataBase,
		daf.LinkedDataBase,
	)
	return daftest.Build(daftest.Spec{
		Text:    text,
		Data:    daftest.Words(daf.ImportPointerMarker),
		BSSSize: 0x5c,
		Entries: daf.Entries{Start: 0, Pause: 0xdc, Resume: 0xdc, Destroy: 0xdc, Paint: 0xdc, HandleEvent: 0xcc},
		TextRelocations: []daftest.Relocation{
			{Offset: 0xe0, Target: daf.TargetData},
			{Offset: 0xe4, Target: daf.TargetText},
			{Offset: 0xe8, Target: daf.TargetData},
			{Offset: 0xec, Target: daf.TargetData},
		},
		Resources: []daf.Resource{{Name: "note.txt", Data: []byte("resource")}},
	})
}

func newSyntheticClet(t *testing.T) *Machine {
	t.Helper()
	return newCletFromArchive(t, map[string][]byte{
		"0000000001.daf": syntheticClet(),
		"0000000001.mod": []byte("installer record"),
		"savedata.dat":   []byte("bundled save"),
	})
}

func newCletFromArchive(t *testing.T, files map[string][]byte) *Machine {
	t.Helper()
	archive := testZIP(t, files)
	created, err := NewFactory().Create(context.Background(), machinecore.Source{
		Name:     "clet.zip",
		ReaderAt: bytes.NewReader(archive),
		Size:     int64(len(archive)),
	})
	check(t, err)
	machine := created.(*Machine)
	t.Cleanup(func() { _ = machine.Close() })
	return machine
}

func cletWord(t *testing.T, machine *Machine, offset uint32) uint32 {
	t.Helper()
	var word [4]byte
	check(t, machine.cpu.ReadMemory(machine.clet.dataBase+offset, word[:]))
	return binary.LittleEndian.Uint32(word[:])
}

func stepClet(t *testing.T, machine *Machine, frames int) {
	t.Helper()
	for range frames {
		check(t, machine.StepFrame(context.Background()))
	}
}

// An SKT native WIPI-C archive loads as a Clet: startClet reaches the WIPI-C
// tables through the import pointer, memory IDs are cells holding the data
// pointer, the screen it draws to is presented, and its timer fires.
func TestCletStartsDrawsAndRunsItsTimer(t *testing.T) {
	machine := newSyntheticClet(t)
	if info := machine.ImageInfo(); info.SourceKind != loader.KindDAF || info.ProfileID != CletProfileID {
		t.Fatalf("image info = %+v", info)
	}
	check(t, machine.Start(context.Background()))
	if state := machine.State(); state != machinecore.StatePaused {
		t.Fatalf("state after startClet = %s", state)
	}

	id := cletWord(t, machine, 0x0c)
	if id == 0 {
		t.Fatal("MC_knlCalloc returned no memory ID")
	}
	var cell [8]byte
	check(t, machine.cpu.ReadMemory(id, cell[:4]))
	pointer := binary.LittleEndian.Uint32(cell[:4])
	check(t, machine.cpu.ReadMemory(pointer, cell[4:]))
	if pointer == 0 || pointer == id || binary.LittleEndian.Uint32(cell[4:]) != 0x34 {
		t.Fatalf("memory ID %#x holds pointer %#x with value %#x", id, pointer, binary.LittleEndian.Uint32(cell[4:]))
	}

	red := color.RGBAModel.Convert(machine.Framebuffer().At(0, 0)).(color.RGBA)
	if red.R < 0xf0 || red.G != 0 || red.B != 0 {
		t.Fatalf("presented pixel = %+v, want the red the Clet wrote", red)
	}
	screen := machine.wipi.Framebuffers[machine.wipi.ScreenHandle]
	rowBytes := uint32(screen.Width * screen.BitsPerPixel / 8)
	guardStart := screen.Pixels - rowBytes*cletScreenGuardRows
	if machine.wipi.ScreenPixelGuardRows != cletScreenGuardRows ||
		machine.wipi.Heap.Allocations[guardStart] == 0 {
		t.Fatalf("screen guard: rows=%d pixels=%#x allocations=%v",
			machine.wipi.ScreenPixelGuardRows, screen.Pixels,
			machine.wipi.Heap.Allocations)
	}

	if got := cletWord(t, machine, 0x10); got != 0 {
		t.Fatalf("timer fired before its timeout: parameter %d", got)
	}
	stepClet(t, machine, int(60*time.Millisecond/guest.WIPIFrameDuration)+1)
	if got := cletWord(t, machine, 0x10); got != 7 {
		t.Fatalf("timer callback parameter = %d, want 7", got)
	}
	if names := machine.WIPIUnimplementedAPIs(); len(names) != 0 {
		t.Fatalf("unimplemented calls: %v", names)
	}
}

func TestCletPrivateImportBindings(t *testing.T) {
	machine := newSyntheticClet(t)
	var encoded [4]byte
	mediaSlot := cletImportTableBase +
		uint32(cletMediaPackage*cletImportSlots*4) + 0x60
	check(t, machine.cpu.ReadMemory(mediaSlot, encoded[:]))
	if got, want := binary.LittleEndian.Uint32(encoded[:]),
		machine.wipi.Layout.StubByName["MC_mdaSetMuteState"]; got != want {
		t.Fatalf("media +0x60 = %#x, want mute setter %#x", got, want)
	}

	output := machine.clet.dataBase + 0x30
	check(t, machine.cpu.WriteRegister(cpu.RegisterR0, 0))
	check(t, machine.cpu.WriteRegister(cpu.RegisterR1, output))
	trap := cletFirstUnboundStub() +
		uint32((cletGraphicsPackage*cletImportSlots+0xd0/4)*4)
	handled, err := machine.clet.dispatchUnboundTrap(machine.wipi, trap)
	check(t, err)
	if handle := cletWord(t, machine, 0x30); !handled || handle == 0 ||
		handle != machine.wipi.ScreenHandle {
		t.Fatalf("extended screen import: handled=%t handle=%#x screen=%#x",
			handled, handle, machine.wipi.ScreenHandle)
	}
}

// A later packaging puts the application in a folder beside a ".mob" record
// and tags its executable differently. The folder is the application's
// directory: MC_fs names what is in it without the folder, and nothing
// outside it.
func TestCletRunsAFolderedRevisedPackage(t *testing.T) {
	executable := syntheticClet()
	copy(executable[daf.OuterHeaderSize:], daf.RevisedMagic)
	machine := newCletFromArchive(t, map[string][]byte{
		"handset_0000000002/0000000002.daf": executable,
		"handset_0000000002/0000000002.mob": []byte("installer record"),
		"handset_0000000002/savedata.dat":   []byte("bundled save"),
		"notes.json":                        []byte("{}"),
	})
	if info := machine.ImageInfo(); info.SourceKind != loader.KindDAF || info.ProfileID != CletProfileID {
		t.Fatalf("image info = %+v", info)
	}
	check(t, machine.Start(context.Background()))
	if id := cletWord(t, machine, 0x0c); id == 0 {
		t.Fatal("startClet did not run")
	}

	name := machine.clet.dataBase + 0x30
	exists := func(path string) uint32 {
		t.Helper()
		check(t, machine.cpu.WriteMemory(name, append([]byte(path), 0)))
		return cletCall(t, machine, "MC_fsIsExist", name, 1)
	}
	if status := exists("savedata.dat"); status != 0 {
		t.Fatalf("bundled file: MC_fsIsExist = %d", int32(status))
	}
	for _, path := range []string{"notes.json", "handset_0000000002/savedata.dat", "0000000002.mob"} {
		if status := exists(path); status == 0 {
			t.Errorf("%s is visible to the application", path)
		}
	}
}

// cletCall dispatches one bound WIPI-C import with the Clet's argument
// registers and returns its result.
func cletCall(t *testing.T, machine *Machine, name string, args ...uint32) uint32 {
	t.Helper()
	for register, value := range args {
		check(t, machine.cpu.WriteRegister(uint32(register), value))
	}
	check(t, machine.cpu.WriteRegister(cpu.RegisterLR, guest.ReturnSentinel|1))
	handled, err := machine.wipi.DispatchTrap(context.Background(),
		machine.wipi.Layout.StubByName[name]&^1)
	check(t, err)
	if !handled {
		t.Fatalf("%s is not bound", name)
	}
	result, err := machine.cpu.ReadRegister(cpu.RegisterR0)
	check(t, err)
	return result
}

// An SKT title composes its own text and sprites out of the image
// framebuffer, and the only transparency it can see there is the pixel its
// platform stores for a transparent source pixel.
func TestCletImageMarksTransparencyWithThePlatformPixel(t *testing.T) {
	machine := newSyntheticClet(t)
	word := func(address uint32) uint32 {
		t.Helper()
		var encoded [4]byte
		check(t, machine.cpu.ReadMemory(address, encoded[:]))
		return binary.LittleEndian.Uint32(encoded[:])
	}
	// A glyph pixel beside a background the source hides behind its alpha.
	sprite := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	sprite.SetNRGBA(0, 0, color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff})
	sprite.SetNRGBA(1, 0, color.NRGBA{G: 0x20, B: 0x08})
	var encoded bytes.Buffer
	check(t, png.Encode(&encoded, sprite))

	source := cletCall(t, machine, "MC_knlCalloc", uint32(encoded.Len()))
	check(t, machine.cpu.WriteMemory(word(source), encoded.Bytes()))
	output := machine.clet.dataBase + 0x30
	if status := cletCall(t, machine, "MC_grpCreateImage",
		output, source, 0, uint32(encoded.Len())); status != uint32(guest.WIPIImageDone) {
		t.Fatalf("MC_grpCreateImage returned %d", int32(status))
	}
	// The title's own route to the pixels: framebuffer handle, descriptor,
	// pixel memory ID.
	framebuffer := cletCall(t, machine, "MC_grpGetImageFrameBuffer", word(output))
	pixels := word(word(word(framebuffer) + 16))
	var raw [4]byte
	check(t, machine.cpu.ReadMemory(pixels, raw[:]))
	glyph := binary.LittleEndian.Uint16(raw[:2])
	background := binary.LittleEndian.Uint16(raw[2:])
	if glyph != 0xffff || uint32(background) != cletTransparentImagePixel {
		t.Fatalf("image pixels = %#04x, %#04x; want 0xffff and the transparent pixel %#04x",
			glyph, background, cletTransparentImagePixel)
	}
}

// Keys reach handleCletEvent as the standard press and release events, a
// reset starts the Clet over, and a saved state resumes it without running
// startClet again.
func TestCletInputResetAndSavedState(t *testing.T) {
	machine := newSyntheticClet(t)
	check(t, machine.Start(context.Background()))

	check(t, machine.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}))
	stepClet(t, machine, 2)
	key := cletWord(t, machine, 0x18)
	if got := cletWord(t, machine, 0x14); got != cletKeyPressEvent || key == 0 {
		t.Fatalf("press event = type %d key %#x", got, key)
	}
	if got := cletWord(t, machine, 0x10); got != 0 {
		t.Fatalf("timer fired before its timeout: parameter %d", got)
	}

	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))
	check(t, machine.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: false}))
	stepClet(t, machine, 8)
	if got := cletWord(t, machine, 0x14); got != cletKeyReleaseEvent || cletWord(t, machine, 0x18) != key {
		t.Fatalf("release event = type %d key %#x", got, cletWord(t, machine, 0x18))
	}
	if got := cletWord(t, machine, 0x10); got != 7 {
		t.Fatalf("timer parameter before restore = %d", got)
	}
	check(t, machine.LoadState(bytes.NewReader(saved.Bytes())))
	if got := cletWord(t, machine, 0x10); got != 0 {
		t.Fatalf("restored state already ran the timer: %d", got)
	}
	if got := cletWord(t, machine, 0x14); got != cletKeyPressEvent {
		t.Fatalf("restored state lost the last event: %d", got)
	}
	stepClet(t, machine, 8)
	if got := cletWord(t, machine, 0x10); got != 7 {
		t.Fatalf("timer did not fire after restore: %d", got)
	}

	check(t, machine.Reset(context.Background()))
	if got := cletWord(t, machine, 0x14); got != 0 {
		t.Fatalf("reset kept Clet data: event type %d", got)
	}
	check(t, machine.Start(context.Background()))
	if cletWord(t, machine, 0x0c) == 0 {
		t.Fatal("startClet did not run again after reset")
	}
	stepClet(t, machine, 8)
	if got := cletWord(t, machine, 0x10); got != 7 {
		t.Fatalf("timer did not fire after reset: %d", got)
	}
}

func TestCletCanceledFramePreservesTimerAndKey(t *testing.T) {
	m := newSyntheticClet(t)
	check(t, m.Start(t.Context()))
	stepClet(t, m, 2)
	before := m.GuestTime()
	check(t, m.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.StepFrame(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("step = %v", err)
	}
	if got := m.GuestTime(); got != before {
		t.Fatalf("clock advanced from %v to %v", before, got)
	}
	stepClet(t, m, 1)
	if got := cletWord(t, m, 0x14); got != cletKeyPressEvent {
		t.Fatalf("missing key press, event = %d", got)
	}
	stepClet(t, m, 7)
	if got := cletWord(t, m, 0x10); got != 7 {
		t.Fatalf("timer parameter = %d", got)
	}
}

type cancelCallbackBackend struct {
	cpu.Backend
	cancel       context.CancelFunc
	instructions uint64
	restoreErr   error
}

func (b *cancelCallbackBackend) RestoreContext(saved []byte) error {
	if b.restoreErr != nil {
		return b.restoreErr
	}
	return b.Backend.RestoreContext(saved)
}

func (b *cancelCallbackBackend) Run(ctx context.Context, pc uint32, _ cpu.Mode, _ uint64) cpu.Result {
	b.cancel()
	return cpu.Result{Reason: cpu.StopRequested, PC: pc, Err: ctx.Err(), Instructions: b.instructions}
}

func TestCletInterruptedBatchPreservesUnstartedCallbacks(t *testing.T) {
	for _, executed := range []uint64{0, 1} {
		m := newSyntheticClet(t)
		check(t, m.Start(t.Context()))
		press, _ := m.clet.inputCallback(machinecore.InputEvent{Control: "ok", Pressed: true})
		release, _ := m.clet.inputCallback(machinecore.InputEvent{Control: "ok"})
		m.wipi.PendingCallbacks = append(m.wipi.PendingCallbacks, press, release)
		ctx, cancel := context.WithCancel(t.Context())
		original := m.cpu
		m.cpu = &cancelCallbackBackend{Backend: original, cancel: cancel, instructions: executed}
		err := m.StepFrame(ctx)
		cancel()
		m.cpu = original
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupted step = %v", err)
		}
		pending := m.wipi.PendingCallbacks
		if len(pending) != 2-int(executed) || pending[len(pending)-1] != release || (executed == 0 && pending[0] != press) {
			t.Fatalf("after %d instructions: pending = %+v", executed, pending)
		}
		stepClet(t, m, 1)
		if got := cletWord(t, m, 0x14); got != cletKeyReleaseEvent {
			t.Fatalf("last event = %d", got)
		}
		check(t, m.SaveState(io.Discard))
	}
}

func TestCletRestoreResumesInputAndAudioAtSavedTime(t *testing.T) {
	m := newSyntheticClet(t)
	session, err := debugkit.New(m, debugkit.Options{})
	check(t, err)
	check(t, session.Start(t.Context()))
	check(t, session.Step(t.Context(), 2))
	slot := filepath.Join(t.TempDir(), "slot.state")
	check(t, session.SaveState(slot))
	check(t, session.Step(t.Context(), 20))
	check(t, session.LoadState(slot))
	marker := m.DrainAudio()
	if marker.Generation == 0 || marker.Generation != m.VideoPresentation().Generation {
		t.Fatalf("restored audio marker = %+v", marker)
	}
	check(t, session.KeyDown("ok"))
	check(t, session.Step(t.Context(), 1))
	if got := cletWord(t, m, 0x14); got != cletKeyPressEvent {
		t.Fatalf("first input after restore = %d", got)
	}
	if next := m.DrainAudio(); next.Generation != 0 && next.Generation != marker.Generation {
		t.Fatalf("silent frame changed generation from %d to %d", marker.Generation, next.Generation)
	}
}

func TestCletInterruptedCallbackCannotHideFailedRestore(t *testing.T) {
	m := newSyntheticClet(t)
	check(t, m.Start(t.Context()))
	check(t, m.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failure := errors.New("failed to restore CPU registers")
	m.cpu = &cancelCallbackBackend{Backend: m.cpu, cancel: cancel, restoreErr: failure}
	if err := m.StepFrame(ctx); !errors.Is(err, failure) || m.State() != machinecore.StateFaulted {
		t.Fatalf("step = %v, state = %s", err, m.State())
	}
	if err := m.SaveState(io.Discard); err == nil {
		t.Fatal("saved a faulted guest")
	}
}

// Diagnostics read the machine's last result. A started Clet runs only
// callbacks, so the result must follow them; frames without one leave it.
func TestCletLastResultFollowsItsCallbacks(t *testing.T) {
	machine := newSyntheticClet(t)
	check(t, machine.Start(context.Background()))
	started := machine.LastResult()
	check(t, machine.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}))
	stepClet(t, machine, 1)
	event := machine.LastResult()
	if event.Instructions == 0 || event.Instructions == started.Instructions {
		t.Fatalf("result after an event = %+v, after startClet %+v", event, started)
	}
	stepClet(t, machine, 1)
	if idle := machine.LastResult(); idle != event {
		t.Fatalf("result after an idle frame = %+v, want %+v", idle, event)
	}
}

func TestCletSetTimerReadsTimeoutFromR1(t *testing.T) {
	m := newSyntheticClet(t)
	check(t, m.Start(t.Context()))
	const timerCallback = cletTextBase + 0xc0
	timer := m.clet.dataBase + 0x40
	cletSlot(t, m, cletKernelPackage, 0x64, timer, timerCallback)
	if status := cletSlot(t, m, cletKernelPackage, 0x68, timer, 200, 0, 9); status != 0 {
		t.Fatalf("MC_knlSetTimer = %d", int32(status))
	}
	stepClet(t, m, int(150*time.Millisecond/guest.WIPIFrameDuration))
	if got := cletWord(t, m, 0x10); got != 7 {
		t.Fatalf("parameter before the timeout = %d, want the first timer's 7", got)
	}
	stepClet(t, m, int(100*time.Millisecond/guest.WIPIFrameDuration))
	if got := cletWord(t, m, 0x10); got != 9 {
		t.Fatalf("parameter after the timeout = %d, want 9", got)
	}
	if names := m.WIPIUnimplementedAPIs(); len(names) != 0 {
		t.Fatalf("unimplemented calls: %v", names)
	}
}

func TestCletLoadsStateSavedAfterUnknownCall(t *testing.T) {
	m := newSyntheticClet(t)
	check(t, m.Start(t.Context()))
	cletSlot(t, m, cletMediaPackage, 0x5c, 3, 1)
	cletSlot(t, m, cletGraphicsPackage, 0xd0, 0, m.clet.dataBase+0x30)
	if names := m.WIPIUnimplementedAPIs(); len(names) != 1 || names[0] != "SKT.package7+0x5c" {
		t.Fatalf("unimplemented calls: %v", names)
	}
	var saved bytes.Buffer
	check(t, m.SaveState(&saved))
	check(t, m.LoadState(&saved))
	stepClet(t, m, 8)
	if got := cletWord(t, m, 0x10); got != 7 {
		t.Fatalf("timer did not fire after restore: %d", got)
	}
}
