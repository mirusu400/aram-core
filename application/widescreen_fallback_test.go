package application

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"strings"
	"testing"

	ktfrt "github.com/mirusu400/aram-core/application/internal/ktf"
	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	shared "github.com/mirusu400/aram-core/runtime"
)

// faultOnceBackend is the portable interpreter with one injected fault: the
// first Run after armed is set stops on an invalid address, as the widened
// corpus titles that fault during start-up do.
type faultOnceBackend struct {
	*interpreter.Backend
	armed bool
}

func (b *faultOnceBackend) Run(ctx context.Context, pc uint32, mode cpu.Mode, budget uint64) cpu.Result {
	if b.armed {
		b.armed = false
		return cpu.Result{Reason: cpu.StopFault, PC: pc, Err: fmt.Errorf("injected start-up fault: %w", cpu.ErrInvalidAddress)}
	}
	return b.Backend.Run(ctx, pc, mode, budget)
}

func syntheticKTFArchive(t *testing.T, client []byte) []byte {
	t.Helper()
	jar := testZIP(t, map[string][]byte{"client.bin4096": client})
	return testZIP(t, map[string][]byte{
		"01020304.jar": jar,
		"__adf__":      []byte("PID:PD000001\nAID:01020304\nMClass:GameMain\nDisplaySize:240*320\n"),
	})
}

// createFaultingKTF loads a synthetic KTF title through a factory whose first
// CPU backend faults on the first guest run after Create.
func createFaultingKTF(t *testing.T, aspect image.Point, client []byte) (*Machine, *[]*faultOnceBackend) {
	t.Helper()
	return createWithFaultingCPU(t, aspect, "widened.zip", syntheticKTFArchive(t, client))
}

func createWithFaultingCPU(t *testing.T, aspect image.Point, name string, data []byte) (*Machine, *[]*faultOnceBackend) {
	t.Helper()
	backends := &[]*faultOnceBackend{}
	factory := NewFactory()
	factory.GuestAspect = aspect
	factory.NewCPU = func() cpu.Backend {
		backend := &faultOnceBackend{Backend: interpreter.New()}
		*backends = append(*backends, backend)
		return backend
	}
	created, err := factory.Create(context.Background(), machinecore.Source{
		Name: name, ReaderAt: bytes.NewReader(data), Size: int64(len(data)),
	})
	check(t, err)
	machine := created.(*Machine)
	t.Cleanup(func() { _ = machine.Close() })
	(*backends)[0].armed = true
	return machine, backends
}

func TestWidenedTitleThatFaultsBeforeInputRestartsAtNativeWidth(t *testing.T) {
	machine, backends := createWithFaultingCPU(t, image.Pt(16, 9), "widened.dat", syntheticEADS())
	if got := machine.frame.Bounds(); got != image.Rect(0, 0, 568, 320) {
		t.Fatalf("widened guest frame = %v", got)
	}
	// Storage the title had before it started must survive the reload.
	check(t, machine.wipi.Services.Storage.WriteFile(shared.NamespacePrivate, "save.dat", []byte{1, 2, 3}))

	if err := machine.Start(context.Background()); err != nil {
		t.Fatalf("start after the widened fault: %v", err)
	}
	if len(*backends) != 2 {
		t.Fatalf("CPU backends = %d, want the faulted one replaced", len(*backends))
	}
	if got := machine.frame.Bounds(); got != image.Rect(0, 0, 240, 320) {
		t.Fatalf("guest frame after fallback = %v, want the native 240x320", got)
	}
	if got := machine.Framebuffer().Bounds(); got != image.Rect(0, 0, 568, 320) {
		t.Fatalf("output after fallback = %v, want the requested 568 width kept", got)
	}
	fault := machine.WidescreenFault()
	if !strings.Contains(fault, "568-pixel") || !strings.Contains(fault, "injected start-up fault") {
		t.Fatalf("WidescreenFault = %q", fault)
	}
	if got := machine.ImageGeneration(); got != 1 {
		t.Fatalf("ImageGeneration = %d, want 1", got)
	}
	save, err := machine.wipi.Services.Storage.ReadFile(shared.NamespacePrivate, "save.dat")
	check(t, err)
	if !bytes.Equal(save, []byte{1, 2, 3}) {
		t.Fatalf("save after fallback = %v", save)
	}
	if output, _ := machine.FramePresentation(); output.Bounds() != image.Rect(0, 0, 568, 320) {
		t.Fatalf("presented frame after fallback = %v", output.Bounds())
	}
}

func TestWidenedFaultAfterInputIsReportedAsIs(t *testing.T) {
	machine, backends := createFaultingKTF(t, image.Pt(16, 9), syntheticKTFClient())
	check(t, machine.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}))
	err := machine.Start(context.Background())
	if err == nil || !strings.Contains(err.Error(), "injected start-up fault") {
		t.Fatalf("start = %v, want the injected fault", err)
	}
	if len(*backends) != 1 || machine.frame.Bounds().Dx() != 568 || machine.ImageGeneration() != 0 {
		t.Fatalf("title reloaded after the player had pressed a key: backends=%d frame=%v",
			len(*backends), machine.frame.Bounds())
	}
}

func TestNativeFaultIsNotRetried(t *testing.T) {
	machine, backends := createFaultingKTF(t, image.Point{}, syntheticKTFClient())
	if err := machine.Start(context.Background()); err == nil {
		t.Fatal("start succeeded past the injected fault")
	}
	if len(*backends) != 1 || machine.WidescreenFault() != "" {
		t.Fatal("a title at its native width was reloaded")
	}
}

func TestTitleThatAlsoFaultsAtNativeWidthReportsBothFaults(t *testing.T) {
	client := syntheticKTFClient()
	// The class loader's entry reads 0x80000000: movs r0,#1; lsls r0,#31;
	// ldr r0,[r0]; bx lr. It faults at every width.
	copy(client[0x40:], []byte{0x01, 0x20, 0xc0, 0x07, 0x00, 0x68, 0x70, 0x47})
	binary.LittleEndian.PutUint32(client[0x170:], (ktfrt.ImageBase+0x40)|1)
	machine, backends := createFaultingKTF(t, image.Pt(16, 9), client)
	(*backends)[0].armed = false
	err := machine.Start(context.Background())
	if err == nil {
		t.Fatal("start succeeded")
	}
	message := err.Error()
	if !strings.Contains(message, "at native width") || !strings.Contains(message, "568-pixel widescreen frame") ||
		strings.Count(message, "invalid guest address: 0x80000000") != 2 {
		t.Fatalf("error does not name both faults: %v", err)
	}
	if machine.State() != machinecore.StateFaulted || machine.frame.Bounds().Dx() != 240 ||
		machine.Framebuffer().Bounds().Dx() != 568 {
		t.Fatalf("state=%v frame=%v", machine.State(), machine.frame.Bounds())
	}
}

func TestWidenedTitleThatFaultsInItsFirstFrameRestartsAtNativeWidth(t *testing.T) {
	machine, backends := createWithFaultingCPU(t, image.Pt(16, 9), "widened.dat", syntheticEADS())
	(*backends)[0].armed = false
	check(t, machine.Start(context.Background()))
	(*backends)[0].armed = true
	if err := machine.StepFrame(context.Background()); err != nil {
		t.Fatalf("first frame after the widened fault: %v", err)
	}
	if len(*backends) != 2 || machine.frame.Bounds().Dx() != 240 || machine.Framebuffer().Bounds().Dx() != 568 {
		t.Fatalf("backends=%d frame=%v", len(*backends), machine.frame.Bounds())
	}
}
