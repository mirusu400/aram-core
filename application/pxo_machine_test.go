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
	for offset, instruction := range []uint16{0x4b02, 0x6018, 0x6059, 0x4770} {
		binary.LittleEndian.PutUint16(image[0x20+offset*2:], instruction)
	}
	binary.LittleEndian.PutUint32(image[0x2c:], 0x70)
	return &pxoloader.Package{Descriptor: descriptor, Image: image}
}
