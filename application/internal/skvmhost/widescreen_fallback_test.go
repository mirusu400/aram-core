package skvmhost

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"strings"
	"testing"

	"github.com/mirusu400/aram-core/application/internal/guestgeom"
	machinecore "github.com/mirusu400/aram-core/core"
)

// testClassAssembler writes a minimal class file. Constants are added while
// method code is built, so code can name them.
type testClassAssembler struct {
	pool  bytes.Buffer
	count uint16
	seen  map[string]uint16
}

func (a *testClassAssembler) constant(key string, write func()) uint16 {
	if index, ok := a.seen[key]; ok {
		return index
	}
	if a.seen == nil {
		a.count = 1
		a.seen = map[string]uint16{}
	}
	write()
	index := a.count
	a.count++
	a.seen[key] = index
	return index
}

func (a *testClassAssembler) u2(value uint16) { _ = binary.Write(&a.pool, binary.BigEndian, value) }

func (a *testClassAssembler) utf(value string) uint16 {
	return a.constant("utf:"+value, func() {
		a.pool.WriteByte(1)
		a.u2(uint16(len(value)))
		a.pool.WriteString(value)
	})
}

func (a *testClassAssembler) class(name string) uint16 {
	utf := a.utf(name)
	return a.constant("class:"+name, func() {
		a.pool.WriteByte(7)
		a.u2(utf)
	})
}

// method returns the Methodref owner.name desc as two big-endian bytes.
func (a *testClassAssembler) method(owner, name, desc string) []byte {
	class, nameIndex, descIndex := a.class(owner), a.utf(name), a.utf(desc)
	nat := a.constant("nat:"+name+desc, func() {
		a.pool.WriteByte(12)
		a.u2(nameIndex)
		a.u2(descIndex)
	})
	ref := a.constant("method:"+owner+"."+name+desc, func() {
		a.pool.WriteByte(10)
		a.u2(class)
		a.u2(nat)
	})
	return []byte{byte(ref >> 8), byte(ref)}
}

type testClassMethod struct {
	name, desc string
	code       []byte
}

func (a *testClassAssembler) build(name, super string, methods ...testClassMethod) []byte {
	this, parent, code := a.class(name), a.class(super), a.utf("Code")
	type encoded struct{ name, desc uint16 }
	names := make([]encoded, len(methods))
	for index, method := range methods {
		names[index] = encoded{a.utf(method.name), a.utf(method.desc)}
	}
	var out bytes.Buffer
	u2 := func(value uint16) { _ = binary.Write(&out, binary.BigEndian, value) }
	u4 := func(value uint32) { _ = binary.Write(&out, binary.BigEndian, value) }
	u4(0xcafebabe)
	u2(3)
	u2(45)
	u2(a.count)
	out.Write(a.pool.Bytes())
	u2(0x0021)
	u2(this)
	u2(parent)
	u2(0) // interfaces
	u2(0) // fields
	u2(uint16(len(methods)))
	for index, method := range methods {
		u2(0x0001)
		u2(names[index].name)
		u2(names[index].desc)
		u2(1)
		u2(code)
		u4(uint32(12 + len(method.code)))
		u2(4) // max stack
		u2(2) // max locals
		u4(uint32(len(method.code)))
		out.Write(method.code)
		u2(0) // handlers
		u2(0) // code attributes
	}
	u2(0) // class attributes
	return out.Bytes()
}

func join(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// widthIndexingTitle is a MIDlet whose canvas paints
//
//	new int[1][getWidth() / limit] = 0;
//
// so it throws ArrayIndexOutOfBoundsException out of paint whenever its canvas
// is at least limit pixels wide, as titles that size a table from the
// handset they were built for do in a widened frame.
func widthIndexingTitle(limit uint16) Application {
	const (
		canvas  = "javax/microedition/lcdui/Canvas"
		display = "javax/microedition/lcdui/Display"
		midlet  = "javax/microedition/midlet/MIDlet"
	)
	var screen testClassAssembler
	screenClass := screen.build("Screen", canvas,
		testClassMethod{"<init>", "()V", join([]byte{0x2a, 0xb7}, screen.method(canvas, "<init>", "()V"), []byte{0xb1})},
		testClassMethod{"paint", "(Ljavax/microedition/lcdui/Graphics;)V", join(
			[]byte{0x04, 0xbc, 0x0a}, // iconst_1; newarray int
			[]byte{0x2a, 0xb6}, screen.method(canvas, "getWidth", "()I"),
			[]byte{0x11, byte(limit >> 8), byte(limit), 0x6c}, // sipush limit; idiv
			[]byte{0x03, 0x4f, 0xb1},                          // iconst_0; iastore; return
		)},
	)
	var app testClassAssembler
	screenRef := app.class("Screen")
	appClass := app.build("App", midlet,
		testClassMethod{"<init>", "()V", join([]byte{0x2a, 0xb7}, app.method(midlet, "<init>", "()V"), []byte{0xb1})},
		testClassMethod{"startApp", "()V", join(
			[]byte{0xbb, byte(screenRef >> 8), byte(screenRef), 0x59, 0xb7}, app.method("Screen", "<init>", "()V"),
			[]byte{0x4c, 0x2a, 0xb8}, app.method(display, "getDisplay", "(Ljavax/microedition/midlet/MIDlet;)Ljavax/microedition/lcdui/Display;"),
			[]byte{0x2b, 0xb6}, app.method(display, "setCurrent", "(Ljavax/microedition/lcdui/Displayable;)V"),
			[]byte{0xb1},
		)},
		testClassMethod{"pauseApp", "()V", []byte{0xb1}},
		testClassMethod{"destroyApp", "(Z)V", []byte{0xb1}},
	)
	return Application{MainClass: "App", Classes: map[string][]byte{"App": appClass, "Screen": screenClass}}
}

func newWidenedJavaMachine(t *testing.T, app Application, native image.Point, aspect image.Point) *Machine {
	t.Helper()
	source := machinecore.Source{ProfileID: "j2me-1.0/generic/generic", SHA256: strings.Repeat("0", 64)}
	m, err := newJavaMachine(context.Background(), source, app, nil, native, 0, 0,
		guestgeom.Widening{Aspect: aspect}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func runJavaFrames(t *testing.T, m *Machine, frames int) {
	t.Helper()
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	for range frames {
		if err := m.StepFrame(context.Background()); err != nil {
			t.Fatalf("frame: %v", err)
		}
	}
}

func (m *Machine) guestWidth() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return int(m.services.Config.Device.ScreenWidth)
}

func TestWidenedJavaTitleThatThrowsBeforeInputRestartsAtNativeWidth(t *testing.T) {
	m := newWidenedJavaMachine(t, widthIndexingTitle(300), image.Pt(240, 320), image.Pt(16, 9))
	if got := m.guestWidth(); got != 568 {
		t.Fatalf("widened canvas = %d", got)
	}
	const wallEpoch = int64(1_795_000_000_000)
	if err := m.SetWallEpoch(wallEpoch); err != nil {
		t.Fatal(err)
	}
	// Storage the title had before it started must survive the rebuild.
	store, err := m.services.Storage.CreateRecordStore(m.owner, "save")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.services.Storage.ReplaceRecords(m.owner, store, 2, map[uint32][]byte{1: {1, 2, 3}}); err != nil {
		t.Fatal(err)
	}

	runJavaFrames(t, m, 10)
	if got := m.guestWidth(); got != 240 {
		t.Fatalf("canvas after the fallback = %d, want the native 240", got)
	}
	if got := m.Framebuffer().Bounds(); got != image.Rect(0, 0, 568, 320) {
		t.Fatalf("output after the fallback = %v, want the requested 568 width kept", got)
	}
	if count, text := m.UncaughtGuestExceptions(); count != 0 {
		t.Fatalf("title still throws at its native width: %d %s", count, text)
	}
	fault := m.WidescreenFault()
	if !strings.Contains(fault, "ArrayIndexOutOfBoundsException") || !strings.Contains(fault, "568-pixel") {
		t.Fatalf("WidescreenFault = %q", fault)
	}
	if got := m.ImageGeneration(); got != 1 {
		t.Fatalf("ImageGeneration = %d, want 1", got)
	}
	if got := m.services.Clock.WallMillis(); got < wallEpoch {
		t.Fatalf("wall clock after the fallback = %d, want the host epoch %d kept", got, wallEpoch)
	}
	persistence := m.vm.ExportPersistence()
	found := false
	for _, store := range persistence.Storage.RecordStores {
		if store.Name == "save" && store.Owner == m.owner && len(store.Records) == 1 &&
			store.Records[0].ID == 1 && bytes.Equal(store.Records[0].Data, []byte{1, 2, 3}) {
			found = true
		}
	}
	if !found {
		t.Fatalf("record store lost across the fallback: %+v", persistence.Storage.RecordStores)
	}
}

func TestWidenedJavaTitleThatThrowsAfterInputKeepsItsWidth(t *testing.T) {
	m := newWidenedJavaMachine(t, widthIndexingTitle(300), image.Pt(240, 320), image.Pt(16, 9))
	if err := m.QueueInput(machinecore.InputEvent{Control: "ok", Pressed: true}); err != nil {
		t.Fatal(err)
	}
	runJavaFrames(t, m, 5)
	if count, _ := m.UncaughtGuestExceptions(); count == 0 {
		t.Fatal("the synthetic title did not throw in its widened canvas")
	}
	if m.guestWidth() != 568 || m.ImageGeneration() != 0 || m.WidescreenFault() != "" {
		t.Fatalf("title rebuilt after the player had pressed a key: width=%d", m.guestWidth())
	}
}

func TestNativeJavaTitleThatThrowsIsNotRebuilt(t *testing.T) {
	m := newWidenedJavaMachine(t, widthIndexingTitle(200), image.Pt(240, 320), image.Point{})
	runJavaFrames(t, m, 5)
	if count, _ := m.UncaughtGuestExceptions(); count == 0 {
		t.Fatal("the synthetic title did not throw at its native width")
	}
	if m.ImageGeneration() != 0 || m.WidescreenFault() != "" {
		t.Fatal("a title at its native width was rebuilt")
	}
}

func TestJavaTitleThatAlsoThrowsAtNativeWidthIsRebuiltOnce(t *testing.T) {
	m := newWidenedJavaMachine(t, widthIndexingTitle(200), image.Pt(240, 320), image.Pt(16, 9))
	runJavaFrames(t, m, 10)
	if count, _ := m.UncaughtGuestExceptions(); count == 0 {
		t.Fatal("the synthetic title did not throw at its native width")
	}
	if m.ImageGeneration() != 1 || m.guestWidth() != 240 || m.Framebuffer().Bounds().Dx() != 568 {
		t.Fatalf("generation=%d width=%d", m.ImageGeneration(), m.guestWidth())
	}
}
