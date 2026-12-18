package brewrt

import (
	"encoding/binary"
	"errors"
	"image/color"
	"testing"
)

// shortTableBMP is a 2x1 4-bit BMP whose color table holds two entries (red,
// green) while its second pixel uses index 15, the shape 카우스블레이드 and
// 소드 데스티니 ship.
func shortTableBMP() []byte {
	const infoSize, used = 40, 2
	pixelOffset := 14 + infoSize + used*4
	data := make([]byte, pixelOffset+4)
	data[0], data[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(data[2:], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[10:], uint32(pixelOffset))
	binary.LittleEndian.PutUint32(data[14:], infoSize)
	binary.LittleEndian.PutUint32(data[18:], 2) // width
	binary.LittleEndian.PutUint32(data[22:], 1) // height
	binary.LittleEndian.PutUint16(data[26:], 1)
	binary.LittleEndian.PutUint16(data[28:], 4)
	binary.LittleEndian.PutUint32(data[46:], used)
	copy(data[54:], []byte{0, 0, 0xff, 0, 0, 0xff, 0, 0}) // BGRx red, green
	data[pixelOffset] = 0x1f                              // pixel 0 = 1, pixel 1 = 15
	return data
}

func TestHandsetBMPPadsAShortColorTable(t *testing.T) {
	decoded, err := decodeHandsetBMP(shortTableBMP())
	if err != nil {
		t.Fatalf("short color table rejected: %v", err)
	}
	// Reading every pixel used to panic in image.Paletted.At.
	if got := color.RGBAModel.Convert(decoded.At(0, 0)).(color.RGBA); got != (color.RGBA{0, 0xff, 0, 0xff}) {
		t.Fatalf("pixel 0 = %v, want green", got)
	}
	if got := color.RGBAModel.Convert(decoded.At(1, 0)).(color.RGBA); got != (color.RGBA{0, 0, 0, 0xff}) {
		t.Fatalf("pixel 1 (index past the table) = %v, want black", got)
	}
	// nativeRGB565 is what createNativeBitmap feeds every decoded image to.
	if data := nativeRGB565(decoded, 4); len(data) != 4 {
		t.Fatalf("converted %d bytes", len(data))
	}
}

func TestHandsetBMPLeavesFullTablesAlone(t *testing.T) {
	data := shortTableBMP()
	binary.LittleEndian.PutUint32(data[46:], 0) // biClrUsed 0 means a full table
	if padded := padBMPColorTable(data); &padded[0] != &data[0] {
		t.Fatal("a BMP without a short table was copied")
	}
	truecolor := shortTableBMP()
	binary.LittleEndian.PutUint16(truecolor[28:], 24)
	if padded := padBMPColorTable(truecolor); &padded[0] != &truecolor[0] {
		t.Fatal("a 24-bit BMP was rewritten")
	}
}

// monochromeBMP is a 1-bit BMP of the stated size. With pixels false it is
// the header and color table alone, which is all a decoder needs to decide
// how much to allocate.
func monochromeBMP(width, height int, pixels bool) []byte {
	const infoSize = 40
	pixelOffset := 14 + infoSize + 2*4
	size := pixelOffset
	if pixels {
		size += ((width + 31) / 32 * 4) * height
	}
	data := make([]byte, size)
	data[0], data[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(data[2:], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[10:], uint32(pixelOffset))
	binary.LittleEndian.PutUint32(data[14:], infoSize)
	binary.LittleEndian.PutUint32(data[18:], uint32(width))
	binary.LittleEndian.PutUint32(data[22:], uint32(height))
	binary.LittleEndian.PutUint16(data[26:], 1)
	binary.LittleEndian.PutUint16(data[28:], 1)
	copy(data[54:], []byte{0, 0, 0, 0, 0xff, 0xff, 0xff, 0})
	return data
}

// The decoder allocates from the header's dimensions before it reads a row,
// so the size has to be checked before the decoder runs (issue #690).
func TestHandsetBMPRefusesDimensionsPastTheImageLimit(t *testing.T) {
	// 2000x1000 is exactly maxNativeImagePixels.
	atLimit, err := decodeHandsetBMP(monochromeBMP(2000, 1000, true))
	if err != nil {
		t.Fatalf("an image of exactly the limit was refused: %v", err)
	}
	if size := atLimit.Bounds().Size(); size.X != 2000 || size.Y != 1000 {
		t.Fatalf("decoded %dx%d, want 2000x1000", size.X, size.Y)
	}
	// One row more, in a complete and valid file: only the size check can
	// refuse it.
	if _, err := decodeHandsetBMP(monochromeBMP(2000, 1001, true)); !errors.Is(err, errBREWImageTooLarge) {
		t.Errorf("2000x1001: error = %v, want errBREWImageTooLarge", err)
	}
	// A bare header that claims far more must be refused as well. Which
	// error says so depends on the decoder: newer ones reject the most
	// absurd sizes themselves, before this check sees them.
	for _, size := range [][2]int{{2000, 1001}, {30000, 30000}, {0x7fffffff, 0x7fffffff}} {
		decoded, err := decodeHandsetBMP(monochromeBMP(size[0], size[1], false))
		if err == nil || decoded != nil {
			t.Errorf("%dx%d: a header-only image was decoded", size[0], size[1])
		}
	}
}

// A resource is a two-byte offset, a MIME string and the image. This is the
// path that had no size check of its own.
func TestBREWResourceImageRefusesAnOversizedBMP(t *testing.T) {
	resource := func(bitmap []byte) []byte {
		mime := []byte("image/bmp\x00")
		data := make([]byte, 2, 2+len(mime)+len(bitmap))
		binary.LittleEndian.PutUint16(data, uint16(2+len(mime)))
		return append(append(data, mime...), bitmap...)
	}
	if _, ok := decodeBREWResourceImage(resource(monochromeBMP(30000, 30000, false))); ok {
		t.Fatal("a 30000x30000 resource image was accepted")
	}
	decoded, ok := decodeBREWResourceImage(resource(monochromeBMP(16, 8, true)))
	if !ok || decoded.Bounds().Dx() != 16 || decoded.Bounds().Dy() != 8 {
		t.Fatalf("a 16x8 resource image decoded as %v, %v", decoded, ok)
	}
}
