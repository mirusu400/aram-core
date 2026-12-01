package compallcd

import (
	"image/color"
	"testing"

	"github.com/mirusu400/aram-core/system"
)

func newLCD(t *testing.T, model string) *Device {
	t.Helper()
	d, err := New(model)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Write(8, system.Width16, 1); err != nil {
		t.Fatal(err)
	}
	return d
}

func send(t *testing.T, d *Device, data bool, value byte) {
	t.Helper()
	word := uint32(value) << 7
	if data {
		word |= 0x8000
	}
	if err := d.Write(0, system.Width16, word); err != nil {
		t.Fatal(err)
	}
	if err := d.Write(2, system.Width16, 0x3120); err != nil {
		t.Fatal(err)
	}
	state, err := d.Read(2, system.Width16)
	if err != nil || state != 0x1120 {
		t.Fatalf("CSR after write = %#x, %v", state, err)
	}
}

func reg(t *testing.T, d *Device, cmd byte, values ...byte) {
	t.Helper()
	send(t, d, false, cmd)
	for _, v := range values {
		send(t, d, true, v)
	}
}

func TestTD014Capture(t *testing.T) {
	d := newLCD(t, "C139")
	if d.Snapshot() != nil || d.HasContent() {
		t.Fatal("unexpected reset image")
	}
	reg(t, d, 0x10, 0)
	reg(t, d, 0x11, 0)
	reg(t, d, 0x12, 95)
	reg(t, d, 0x13, 63)
	reg(t, d, 0x14, 0)
	reg(t, d, 0x15, 0)
	for i := 0; i < 2*96*64; i++ {
		send(t, d, true, 0)
	}
	if d.PixelWrites() != 96*64 || d.Snapshot() != nil {
		t.Fatal("disabled panel after clear")
	}
	reg(t, d, 0x31, 3)
	if d.Snapshot() == nil || d.HasContent() {
		t.Fatal("uniform clear reported as content")
	}
	reg(t, d, 0x10, 9)
	reg(t, d, 0x12, 10)
	reg(t, d, 0x11, 7)
	reg(t, d, 0x13, 7)
	reg(t, d, 0x14, 9)
	reg(t, d, 0x15, 7)
	send(t, d, true, 0xf8)
	send(t, d, true, 0)
	if d.HasContent() {
		t.Fatal("incomplete two-pixel window")
	}
	send(t, d, true, 7)
	send(t, d, true, 0xe0)
	img := d.Snapshot()
	if !d.HasContent() || img.RGBAAt(9, 7) != (color.RGBA{255, 0, 0, 255}) || img.RGBAAt(10, 7) != (color.RGBA{0, 255, 0, 255}) {
		t.Fatal("incorrect RGB565 scanout")
	}
	img.SetRGBA(9, 7, color.RGBA{})
	if d.Snapshot().RGBAAt(9, 7).R != 255 {
		t.Fatal("snapshot aliases GRAM")
	}
	if err := d.Reset(); err != nil || d.PixelWrites() != 0 || d.HasContent() {
		t.Fatal("reset failed")
	}
}

func TestSSD1783PackedPairs(t *testing.T) {
	d := newLCD(t, "C155")
	reg(t, d, 0x94)
	reg(t, d, 0xaf)
	reg(t, d, 0xbc, 0, 0, 2)
	reg(t, d, 0x15, 3, 3)
	reg(t, d, 0x75, 5, 6)
	reg(t, d, 0x5c, 0xf0, 0x00, 0xf0, 0x00, 0xf0, 0)
	img := d.Snapshot()
	if img == nil || img.Rect.Dx() != 98 || img.Rect.Dy() != 67 || d.PixelWrites() != 4 {
		t.Fatal("unexpected packed surface")
	}
	for _, c := range []struct {
		x, y int
		want color.RGBA
	}{{6, 5, color.RGBA{255, 0, 0, 255}}, {7, 5, color.RGBA{0, 255, 0, 255}}, {6, 6, color.RGBA{0, 0, 255, 255}}, {7, 6, color.RGBA{0, 0, 0, 255}}, {0, 0, color.RGBA{}}} {
		if got := img.RGBAAt(c.x, c.y); got != c.want {
			t.Errorf("(%d,%d) = %v; want %v", c.x, c.y, got, c.want)
		}
	}
	reg(t, d, 0xa7)
	if d.Snapshot().RGBAAt(6, 5) != (color.RGBA{0, 255, 255, 255}) || d.Snapshot().RGBAAt(0, 0).A != 0 {
		t.Fatal("display inversion")
	}
	reg(t, d, 0x95)
	if d.Snapshot() != nil || d.HasContent() {
		t.Fatal("sleeping panel visible")
	}
}

func TestUnsupportedUWire(t *testing.T) {
	d := newLCD(t, "C139")
	for _, c := range []uint32{0x3121, 0x3100, 0x3520} {
		if err := d.Write(2, system.Width16, c); err == nil {
			t.Fatalf("accepted transfer %#x", c)
		}
	}
	if err := d.Write(0, system.Width32, 0); err == nil {
		t.Fatal("accepted word")
	}
	if _, err := d.Read(10, system.Width16); err == nil {
		t.Fatal("accepted invalid register")
	}
	_ = d.Write(8, system.Width16, 0)
	if err := d.Write(2, system.Width16, 0x3120); err == nil {
		t.Fatal("clock disabled")
	}
}
