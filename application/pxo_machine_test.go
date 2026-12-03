package application

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"testing"
	"time"

	pxort "github.com/mirusu400/aram-core/application/internal/pxo"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	"github.com/mirusu400/aram-core/loader"
	pxoloader "github.com/mirusu400/aram-core/loader/pxo"
	"github.com/mirusu400/aram-core/profile"
)

func TestPXOMachineLauncherLifecycle(t *testing.T) {
	pkg := syntheticPXOPackage()
	backend := interpreter.New()
	host := pxort.NewHost(backend)
	host.Handlers[1] = pkg.Descriptor.Entry
	host.ActiveHandler = 1
	runtime, err := pxort.NewRuntime(backend, pkg, host)
	if err != nil {
		t.Fatal(err)
	}
	machine := &pxoMachine{
		state:   machinecore.StateReady,
		pkg:     pkg,
		newCPU:  func() cpu.Backend { return interpreter.New() },
		backend: backend,
		runtime: runtime,
		host:    host,
		budget:  1024,
	}
	t.Cleanup(func() { _ = machine.Close() })
	if err := machine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if machine.State() != machinecore.StateRunning {
		t.Fatalf("state = %s, want running", machine.State())
	}
	frame := machine.Framebuffer()
	if frame == nil || frame.Bounds() != image.Rect(0, 0, 176, 220) {
		t.Fatalf("launcher frame = %v", frame)
	}
	checkDelivery := func(wantEvent uint32) {
		t.Helper()
		var delivered [8]byte
		if err := backend.ReadMemory(0x70, delivered[:]); err != nil {
			t.Fatal(err)
		}
		if event, key := binary.LittleEndian.Uint32(delivered[:4]), binary.LittleEndian.Uint32(delivered[4:]); event != wantEvent || key != 2 {
			t.Fatalf("input delivery = event %#x, key %#x; want event %#x, key 2", event, key, wantEvent)
		}
	}
	if err := machine.QueueInput(machinecore.InputEvent{Control: "up", Pressed: true}); err != nil {
		t.Fatalf("press event: %v", err)
	}
	checkDelivery(pxoKeyPressEvent)
	if err := machine.QueueInput(machinecore.InputEvent{Control: "up", Pressed: false}); err != nil {
		t.Fatalf("release event: %v", err)
	}
	checkDelivery(pxoKeyReleaseEvent)
	frameTime := machine.FrameQuantum()
	queue := func(pressed bool, frame int) {
		t.Helper()
		check(t, machine.QueueInput(machinecore.InputEvent{Control: "up", Pressed: pressed, At: time.Duration(frame) * frameTime}))
	}
	queue(false, 3)
	queue(false, 2)
	queue(true, 2)
	checkDelivery(pxoKeyReleaseEvent)
	check(t, machine.StepFrame(context.Background()))
	checkDelivery(pxoKeyReleaseEvent)
	check(t, machine.Pause())
	if err := machine.StepFrame(context.Background()); err == nil {
		t.Fatal("paused machine advanced a frame")
	}
	check(t, machine.Resume())
	check(t, machine.StepFrame(context.Background()))
	checkDelivery(pxoKeyPressEvent)
	check(t, machine.StepFrame(context.Background()))
	checkDelivery(pxoKeyReleaseEvent)
	if err := machine.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestPXOMachineDiagnosticsAfterClose(t *testing.T) {
	pkg := syntheticPXOPackage()
	backend := interpreter.New()
	host := pxort.NewHost(backend)
	runtime, err := pxort.NewRuntime(backend, pkg, host)
	if err != nil {
		t.Fatal(err)
	}
	machine := &pxoMachine{
		state:   machinecore.StateReady,
		pkg:     pkg,
		backend: backend,
		runtime: runtime,
		host:    host,
	}
	if err := machine.Close(); err != nil {
		t.Fatal(err)
	}
	if got := machine.PXO1PresentCount(); got != 0 {
		t.Fatalf("present count after close = %d, want 0", got)
	}
}

func TestPXOStartRequiresActivatedHandler(t *testing.T) {
	pkg := syntheticPXOPackage()
	backend := interpreter.New()
	host := pxort.NewHost(backend)
	host.Handlers[1] = pkg.Descriptor.Entry
	runtime, err := pxort.NewRuntime(backend, pkg, host)
	check(t, err)
	machine := &pxoMachine{state: machinecore.StateReady, pkg: pkg, backend: backend, runtime: runtime, host: host, budget: 1024}
	t.Cleanup(func() { _ = machine.Close() })
	if err := machine.Start(context.Background()); err == nil {
		t.Fatal("PXO1 machine started without an activated launcher handler")
	}
	if machine.State() != machinecore.StateFaulted {
		t.Fatalf("state = %s, want faulted", machine.State())
	}
}

func TestPXOLauncherMenuOwnsNavigation(t *testing.T) {
	machine, backend, host := startSyntheticPXOMachine(t)
	dispatch := func(call pxort.Call) uint32 {
		t.Helper()
		value, err := host.Dispatch(context.Background(), machine.runtime, call)
		check(t, err)
		return value
	}
	text := func(value string) uint32 {
		t.Helper()
		address := dispatch(pxort.Call{Group: 0x48, Ordinal: 0x165, Args: []uint32{uint32(len(value))}})
		check(t, backend.WriteMemory(address, []byte(value)))
		return address
	}
	dispatch(pxort.Call{Group: 0x44, Ordinal: 0x49, Args: []uint32{0x100}})
	dispatch(pxort.Call{Group: 0x44, Ordinal: 0xda, Args: []uint32{0x100, text("Games\x00")}})
	for index, label := range []string{"Alpha\x00", "Beta\x00", "Gamma\x00"} {
		dispatch(pxort.Call{Group: 0x44, Ordinal: 0x110, Args: []uint32{0, text(label), 0, 0x8002 + uint32(index)}})
	}

	initialized := readPXOWords(t, backend, pxoLauncherScratch)
	for _, step := range []struct {
		control string
		want    uint32
	}{
		{control: "down", want: 1},
		{control: "down", want: 2},
		{control: "down", want: 0},
		{control: "up", want: 2},
		{control: "left", want: 1},
		{control: "right", want: 2},
	} {
		before := machine.Framebuffer()
		check(t, machine.QueueInput(machinecore.InputEvent{Control: step.control, Pressed: true}))
		check(t, machine.QueueInput(machinecore.InputEvent{Control: step.control, Pressed: false}))
		if got := host.Selection(); got != step.want {
			t.Fatalf("%s moved focus to %d, want %d", step.control, got, step.want)
		}
		if got := readPXOWords(t, backend, pxoLauncherScratch); got != initialized {
			t.Fatalf("%s reached the launcher as event %#x key %#x", step.control, got[0], got[1])
		}
		if sameRGBA(t, before, machine.Framebuffer()) {
			t.Fatalf("%s did not redraw the launcher focus", step.control)
		}
	}
	check(t, machine.QueueInput(machinecore.InputEvent{Control: "select", Pressed: true}))
	if got := readPXOWords(t, backend, pxoLauncherScratch); got != [2]uint32{pxoKeyPressEvent, 0x14} {
		t.Fatalf("select delivered event %#x key %#x, want event %#x key 0x14", got[0], got[1], pxoKeyPressEvent)
	}
}

func TestPXOGameHandlerFollowsGuestActivation(t *testing.T) {
	machine, backend, host := startSyntheticPXOMachine(t)
	ctx := context.Background()
	if _, err := host.Dispatch(ctx, machine.runtime, pxort.Call{Group: 0x40, Ordinal: 0xc0}); err != nil {
		t.Fatal(err)
	}
	// Stand in for a launcher that activates its fifth handler on Select.
	host.Handlers[5] = pxoGameStub
	host.ActiveHandler = 5
	check(t, machine.QueueInput(machinecore.InputEvent{Control: "select", Pressed: true}))
	if machine.gameHandler != 5 {
		t.Fatalf("game handler = %d, want guest-activated handler 5", machine.gameHandler)
	}
	if got := readPXOWords(t, backend, pxoGameScratch); got != [2]uint32{5, 1} {
		t.Fatalf("activated handler last saw event %#x arg %#x, want first frame event 5", got[0], got[1])
	}
	check(t, machine.QueueInput(machinecore.InputEvent{Control: "up", Pressed: true}))
	if got := readPXOWords(t, backend, pxoGameScratch); got != [2]uint32{pxoKeyPressEvent, 21} {
		t.Fatalf("game key = event %#x key %#x, want event %#x key 21", got[0], got[1], pxoKeyPressEvent)
	}
	if got := readPXOWords(t, backend, pxoLauncherScratch); got != [2]uint32{pxoKeyPressEvent, 0x14} {
		t.Fatalf("game input reached the launcher as event %#x key %#x", got[0], got[1])
	}
}

func startSyntheticPXOMachine(t *testing.T) (*pxoMachine, cpu.Backend, *pxort.Host) {
	t.Helper()
	pkg := syntheticPXOPackage()
	backend := interpreter.New()
	host := pxort.NewHost(backend)
	host.Handlers[1] = pkg.Descriptor.Entry
	host.ActiveHandler = 1
	runtime, err := pxort.NewRuntime(backend, pkg, host)
	check(t, err)
	machine := &pxoMachine{
		state:   machinecore.StateReady,
		pkg:     pkg,
		newCPU:  func() cpu.Backend { return interpreter.New() },
		backend: backend,
		runtime: runtime,
		host:    host,
		budget:  1024,
	}
	t.Cleanup(func() { _ = machine.Close() })
	check(t, machine.Start(context.Background()))
	return machine, backend, host
}

func readPXOWords(t *testing.T, backend cpu.Backend, address uint32) [2]uint32 {
	t.Helper()
	var words [8]byte
	check(t, backend.ReadMemory(address, words[:]))
	return [2]uint32{binary.LittleEndian.Uint32(words[:4]), binary.LittleEndian.Uint32(words[4:])}
}

func sameRGBA(t *testing.T, left, right image.Image) bool {
	t.Helper()
	a, leftOK := left.(*image.RGBA)
	b, rightOK := right.(*image.RGBA)
	if !leftOK || !rightOK || a == nil || b == nil {
		t.Fatalf("frames = (%T, %T), want *image.RGBA", left, right)
	}
	return a.Rect == b.Rect && bytes.Equal(a.Pix, b.Pix)
}

func TestPXOFactoryClaimsMalformedPXO1(t *testing.T) {
	data := []byte("PXO1malformed")
	_, err := NewFactory().Create(context.Background(), machinecore.Source{
		Name:     "malformed.pxo",
		Format:   string(loader.KindPXO),
		ReaderAt: bytes.NewReader(data),
		Size:     int64(len(data)),
	})
	if err == nil {
		t.Fatal("malformed PXO1 source was accepted")
	}
}

func TestPXOLauncherGuestCode(t *testing.T) {
	for key, want := range map[profile.KeyCode]uint32{
		profile.KeyLeft:   0,
		profile.KeyRight:  1,
		profile.KeyUp:     2,
		profile.KeyDown:   3,
		profile.KeySelect: 0x14,
		profile.KeySend:   0x0d,
		profile.KeyClear:  0x0f,
		profile.KeySoft1:  0x1c,
		profile.Key1:      '1',
	} {
		got, ok := pxoLauncherGuestCode(key)
		if !ok || got != want {
			t.Errorf("pxoLauncherGuestCode(%d) = (%#x, %t), want (%#x, true)", key, got, ok, want)
		}
	}
	if _, ok := pxoLauncherGuestCode(profile.KeySideUp); ok {
		t.Fatal("unsupported side key was accepted")
	}
}

func TestPXOGameGuestCode(t *testing.T) {
	for key, want := range map[profile.KeyCode]uint32{
		profile.Key0:        1,
		profile.Key1:        2,
		profile.Key9:        10,
		profile.KeyAsterisk: 11,
		profile.KeyPound:    12,
		profile.KeySideUp:   13,
		profile.KeySideDown: 14,
		profile.KeySoft1:    15,
		profile.KeySoft2:    16,
		profile.KeySend:     17,
		profile.KeyClear:    18,
		profile.KeyEnd:      19,
		profile.KeySelect:   20,
		profile.KeyUp:       21,
		profile.KeyDown:     22,
		profile.KeyLeft:     23,
		profile.KeyRight:    24,
	} {
		got, ok := pxoGameGuestCode(key)
		if !ok || got != want {
			t.Errorf("pxoGameGuestCode(%d) = (%#x, %t), want (%#x, true)", key, got, ok, want)
		}
	}
	if _, ok := pxoGameGuestCode(profile.KeyPower); ok {
		t.Fatal("unsupported power key was accepted")
	}
}

func syntheticPXOPackage() *pxoloader.Package {
	image := make([]byte, 0x80)
	descriptor := pxoloader.Descriptor{
		DataStart: 0x40,
		DataSize:  0x40,
		DataEnd:   0x80,
		ZeroSize:  0x20,
		DataLoad:  0x40,
		Entry:     0x21,
		GOT:       0x40,
	}
	for index, value := range []uint32{
		descriptor.DataStart,
		descriptor.DataSize,
		descriptor.DataEnd,
		descriptor.ZeroSize,
		descriptor.DataLoad,
		descriptor.Entry,
		descriptor.GOT,
	} {
		binary.LittleEndian.PutUint32(image[index*4:], value)
	}
	// ldr r3, [pc, #8]; str r0, [r3]; str r1, [r3, #4]; bx lr.
	// The literal points at scratch memory used to observe delivered event args.
	// The entry stub and pxoGameStub record into separate scratch words so tests
	// can tell which handler received an event.
	for _, stub := range []struct{ code, scratch uint32 }{
		{code: 0x20, scratch: pxoLauncherScratch},
		{code: pxoGameStub &^ 1, scratch: pxoGameScratch},
	} {
		for offset, instruction := range []uint16{0x4b02, 0x6018, 0x6059, 0x4770} {
			binary.LittleEndian.PutUint16(image[stub.code+uint32(offset)*2:], instruction)
		}
		binary.LittleEndian.PutUint32(image[stub.code+0xc:], stub.scratch)
	}
	return &pxoloader.Package{Descriptor: descriptor, Image: image}
}

const (
	pxoGameStub        = uint32(0x31)
	pxoLauncherScratch = uint32(0x70)
	pxoGameScratch     = uint32(0x78)
)
