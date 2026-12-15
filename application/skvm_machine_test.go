package application

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"github.com/mirusu400/aram-core/application/internal/skvmhost"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	machinecore "github.com/mirusu400/aram-core/core"
	"github.com/mirusu400/aram-core/cpu"
	"github.com/mirusu400/aram-core/cpu/interpreter"
	shared "github.com/mirusu400/aram-core/runtime"
	skengine "github.com/mirusu400/aram-core/skvm"
)

func TestSKVMMachineDoesNotRestartOrDestroyHaltedTitle(t *testing.T) {
	data := syntheticSKVMPackage(t)
	created, err := NewFactory().Create(context.Background(), machinecore.Source{
		Name: "game.zip", ReaderAt: bytes.NewReader(data), Size: int64(len(data)),
	})
	check(t, err)
	machine := created.(*skvmhost.Machine)
	t.Cleanup(func() { _ = machine.Close() })
	check(t, machine.Start(context.Background()))
	_, _, err = machine.VM().InvokeStatic(
		context.Background(), "java/lang/System", "exit", "(I)V", skengine.IntValue(0),
	)
	if !errors.Is(err, skengine.ErrHalted) || !machine.VM().Halted() {
		t.Fatalf("System.exit = %v, halted=%t", err, machine.VM().Halted())
	}
	instructions := machine.VM().Instructions
	check(t, machine.Resume())
	check(t, machine.Stop())
	if got := machine.VM().Instructions; got != instructions {
		t.Fatalf("halted title ran lifecycle bytecode: instructions %d -> %d", instructions, got)
	}
}

func TestFactoryInfersSKVMFramebufferFromResources(t *testing.T) {
	data := syntheticSKVMPackageWithResources(t, map[string][]byte{
		"background.png": syntheticSKVMPNG(t, 120, 146),
	})
	created, err := NewFactory().Create(context.Background(), machinecore.Source{
		Name:     "game.zip",
		ReaderAt: bytes.NewReader(data),
		Size:     int64(len(data)),
	})
	check(t, err)
	t.Cleanup(func() { _ = created.Close() })
	if bounds := created.Framebuffer().Bounds(); bounds.Dx() != 120 ||
		bounds.Dy() != 160 {
		t.Fatalf("inferred framebuffer bounds = %v, want 120x160", bounds)
	}
}

func TestFactoryCreatesSKVMMachineWithSharedServices(t *testing.T) {
	data := syntheticSKVMPackage(t)
	cpuCreations := 0
	factory := NewFactory()
	factory.FramebufferSize = image.Pt(17, 19)
	factory.NewCPU = func() cpu.Backend {
		cpuCreations++
		return interpreter.New()
	}
	created, err := factory.Create(context.Background(), machinecore.Source{
		Name:     "game.zip",
		ReaderAt: bytes.NewReader(data),
		Size:     int64(len(data)),
	})
	check(t, err)
	machine, ok := created.(*skvmhost.Machine)
	if !ok {
		t.Fatalf("Factory.Create returned %T, want *skvmhost.Machine", created)
	}
	t.Cleanup(func() { _ = machine.Close() })
	if cpuCreations != 0 {
		t.Fatalf("Factory created %d ARM backends for an SKVM package", cpuCreations)
	}
	if machine.State() != machinecore.StateReady {
		t.Fatalf("initial state = %s, want ready", machine.State())
	}
	if bounds := machine.Framebuffer().Bounds(); bounds.Dx() != 17 || bounds.Dy() != 19 {
		t.Fatalf("framebuffer bounds = %v, want 17x19", bounds)
	}
	if got := machine.Services().Config.Device.ProfileID; got != skvmhost.ProfileID {
		t.Fatalf("profile = %q, want %q", got, skvmhost.ProfileID)
	}
	store, err := machine.Services().Storage.OpenRecordStore(
		machine.Owner(),
		"installedData",
	)
	check(t, err)
	record, err := machine.Services().Storage.Record(machine.Owner(), store, 4)
	check(t, err)
	nextID, err := machine.Services().Storage.NextRecordID(machine.Owner(), store)
	check(t, err)
	if !bytes.Equal(record, []byte("second")) || nextID != 9 {
		t.Fatalf("installed record store: record=%q next_id=%d", record, nextID)
	}
}

func TestSKVMMachineLifecycleResetAndStateRoundTrip(t *testing.T) {
	data := syntheticSKVMPackage(t)
	created, err := NewFactory().Create(context.Background(), machinecore.Source{
		Name:     "game.zip",
		ReaderAt: bytes.NewReader(data),
		Size:     int64(len(data)),
	})
	check(t, err)
	machine := created.(*skvmhost.Machine)
	t.Cleanup(func() { _ = machine.Close() })

	check(t, machine.Start(context.Background()))
	if machine.State() != machinecore.StatePaused {
		t.Fatalf("state after start = %s, want paused", machine.State())
	}
	if err := machine.QueueInput(machinecore.InputEvent{
		Control: "up",
		Pressed: true,
		At:      5 * time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	frameStartedAt := machine.Services().Clock.Monotonic()
	check(t, machine.StepFrame(context.Background()))
	savedClock := machine.Services().Clock.Monotonic()
	if got, want := machine.FrameQuantum(), savedClock-frameStartedAt; got != want {
		t.Fatalf("frame quantum = %s, want actual clock advance %s", got, want)
	}
	savedInstructions := machine.VM().Instructions
	var saved bytes.Buffer
	check(t, machine.SaveState(&saved))

	check(t, machine.StepFrame(context.Background()))
	if machine.Services().Clock.Monotonic() == savedClock {
		t.Fatal("second frame did not advance virtual time")
	}
	check(t, machine.LoadState(bytes.NewReader(saved.Bytes())))
	if machine.Services().Clock.Monotonic() != savedClock ||
		machine.VM().Instructions != savedInstructions ||
		machine.State() != machinecore.StatePaused {
		t.Fatalf(
			"restored state clock=%s instructions=%d lifecycle=%s",
			machine.Services().Clock.Monotonic(),
			machine.VM().Instructions,
			machine.State(),
		)
	}
	check(t, machine.Services().Storage.WriteFile(
		shared.NamespacePrivate,
		"/save.dat",
		[]byte("persistent SKVM file"),
	))
	check(t, machine.Services().Storage.WriteFile(
		shared.NamespaceTemporary,
		"/discard.tmp",
		[]byte("temporary"),
	))
	store, err := machine.Services().Storage.CreateRecordStore(
		machine.Owner(),
		"scores",
	)
	check(t, err)
	recordID, err := machine.Services().Storage.AddRecord(
		machine.Owner(),
		store,
		[]byte{9, 8, 7, 6},
	)
	check(t, err)
	check(t, machine.Stop())
	check(t, machine.Reset(context.Background()))
	if machine.State() != machinecore.StateReady ||
		machine.Services().Clock.Monotonic() != 0 {
		t.Fatalf(
			"reset state clock=%s lifecycle=%s",
			machine.Services().Clock.Monotonic(),
			machine.State(),
		)
	}
	persisted, err := machine.Services().Storage.ReadFile(
		shared.NamespacePrivate,
		"/save.dat",
	)
	if err != nil || string(persisted) != "persistent SKVM file" {
		t.Fatalf("reset SKVM persistent file = %q, %v", persisted, err)
	}
	if _, err := machine.Services().Storage.ReadFile(
		shared.NamespaceTemporary,
		"/discard.tmp",
	); !errors.Is(err, shared.ErrNotFound) {
		t.Fatalf("reset SKVM temporary file error = %v", err)
	}
	persistedStore, err := machine.Services().Storage.OpenRecordStore(
		machine.Owner(),
		"scores",
	)
	check(t, err)
	persistedRecord, err := machine.Services().Storage.Record(
		machine.Owner(),
		persistedStore,
		recordID,
	)
	if err != nil || !bytes.Equal(persistedRecord, []byte{9, 8, 7, 6}) {
		t.Fatalf(
			"reset SKVM persistent record = %v, %v",
			persistedRecord,
			err,
		)
	}
}

func syntheticSKVMPackage(t *testing.T) []byte {
	return syntheticSKVMPackageWithResources(t, nil)
}

func syntheticSKVMPackageWithResources(
	t *testing.T,
	resources map[string][]byte,
) []byte {
	t.Helper()
	jarFiles := map[string][]byte{
		"Game.class": syntheticSKVMLifecycleClass(t),
		"data.bin":   {1, 2, 3},
	}
	for name, data := range resources {
		jarFiles[name] = data
	}
	jar := syntheticSKVMZIP(t, jarFiles)
	return syntheticSKVMZIP(t, map[string][]byte{
		"game.msd": []byte(
			"MIDlet-Name: Synthetic\n" +
				"MIDlet-Version: 1.0\n" +
				"MIDlet-Vendor: ARAM\n" +
				"MicroEdition-Profile: SKTP-1.0\n" +
				"MIDlet-1: Synthetic,,Game\n",
		),
		"game.jar":           jar,
		"game.mod":           {1},
		"game.wmr":           {2},
		"rs/install#Data.db": []byte("firstsecond"),
		"rs/install#Data.sb": syntheticSKVMRecordStoreMetadata(
			t,
			"installedData",
			9,
			11,
			[][3]uint32{{1, 0, 5}, {4, 5, 6}},
		),
	})
}

func syntheticSKVMZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	for name, data := range files {
		entry, err := writer.Create(name)
		check(t, err)
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	check(t, writer.Close())
	return output.Bytes()
}

func syntheticSKVMRecordStoreMetadata(
	t *testing.T,
	name string,
	nextID, databaseSize uint32,
	records [][3]uint32,
) []byte {
	t.Helper()
	var output bytes.Buffer
	for _, value := range []any{
		uint32(2),
		uint16(len(name)),
		[]byte(name),
		nextID,
		uint32(len(records)),
		databaseSize,
		uint64(0x0102030405060708),
	} {
		check(t, binary.Write(&output, binary.BigEndian, value))
	}
	for _, record := range records {
		for _, value := range record {
			check(t, binary.Write(&output, binary.BigEndian, value))
		}
	}
	return output.Bytes()
}

func syntheticSKVMPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var output bytes.Buffer
	check(t, png.Encode(
		&output,
		image.NewRGBA(image.Rect(0, 0, width, height)),
	))
	return output.Bytes()
}

func syntheticSKVMLifecycleClass(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	u2 := func(value uint16) {
		t.Helper()
		check(t, binary.Write(&output, binary.BigEndian, value))
	}
	u4 := func(value uint32) {
		t.Helper()
		check(t, binary.Write(&output, binary.BigEndian, value))
	}
	utf := func(value string) {
		t.Helper()
		output.WriteByte(1)
		u2(uint16(len(value)))
		output.WriteString(value)
	}
	class := func(name uint16) {
		output.WriteByte(7)
		u2(name)
	}
	method := func(name, descriptor uint16, maxLocals uint16) {
		u2(0x0001)
		u2(name)
		u2(descriptor)
		u2(1)
		u2(7)
		u4(13)
		u2(0)
		u2(maxLocals)
		u4(1)
		output.WriteByte(0xb1)
		u2(0)
		u2(0)
	}

	u4(0xcafebabe)
	u2(3)
	u2(45)
	u2(12)
	utf("Game")             // 1
	class(1)                // 2
	utf("java/lang/Object") // 3
	class(3)                // 4
	utf("<init>")           // 5
	utf("()V")              // 6
	utf("Code")             // 7
	utf("startApp")         // 8
	utf("pauseApp")         // 9
	utf("destroyApp")       // 10
	utf("(Z)V")             // 11
	u2(0x0001)
	u2(2)
	u2(4)
	u2(0)
	u2(0)
	u2(4)
	method(5, 6, 1)
	method(8, 6, 1)
	method(9, 6, 1)
	method(10, 11, 2)
	u2(0)
	return output.Bytes()
}

func TestSKVMMachineRejectsMissingMIDletBeforeCommit(t *testing.T) {
	data := syntheticSKVMPackage(t)
	created, err := NewFactory().Create(t.Context(), machinecore.Source{
		Name: "game.zip", ReaderAt: bytes.NewReader(data), Size: int64(len(data)),
	})
	check(t, err)
	defer created.Close()
	m := created.(*skvmhost.Machine)
	check(t, m.Start(t.Context()))
	var slot bytes.Buffer
	check(t, m.SaveState(&slot))
	// Leave the inner VM valid, but point its host envelope at a missing object.
	corrupt := bytes.Clone(slot.Bytes())
	const classOffset = len("ARAMSKM\x00") + 4 + 4 + sha256.Size
	midletOffset := classOffset + 4 + int(binary.LittleEndian.Uint32(corrupt[classOffset:]))
	binary.LittleEndian.PutUint32(corrupt[midletOffset:], ^uint32(0))
	digest := sha256.Sum256(corrupt[:len(corrupt)-sha256.Size])
	copy(corrupt[len(corrupt)-sha256.Size:], digest[:])
	check(t, m.StepFrame(t.Context()))
	var before, after bytes.Buffer
	check(t, m.SaveState(&before))
	if err := m.LoadState(bytes.NewBuffer(corrupt)); err == nil || !strings.Contains(err.Error(), "MIDlet reference is missing") {
		t.Fatalf("invalid MIDlet: %v", err)
	}
	check(t, m.SaveState(&after))
	if !bytes.Equal(before.Bytes(), after.Bytes()) {
		t.Fatal("rejected envelope changed the running machine")
	}
	check(t, m.LoadState(&slot))
	if slot.Len() != 0 {
		t.Fatal("state bytes were not consumed")
	}
	check(t, m.StepFrame(t.Context()))
}
