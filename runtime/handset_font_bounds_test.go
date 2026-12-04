package runtime

import (
	"errors"
	"testing"
)

// A glyph's bitmap is one 12-pixel cell. An advance wider than the cell, which
// a registered font may declare, must not read past it (issue #673).
func TestRasterHandsetGlyphWithWideAdvance(t *testing.T) {
	bitmap := make([]byte, handsetGlyphSourceWidth*handsetGlyphSourceHeight/2)
	for index := range bitmap {
		bitmap[index] = 0xff
	}
	for _, advance := range []int32{13, 16, 255} {
		glyph := rasterHandsetGlyph(FontDescriptor{Size: 12}, 'A', advance, bitmap)
		if glyph.Advance != advance || glyph.Width != handsetGlyphSourceWidth {
			t.Fatalf("advance %d rastered as advance %d width %d", advance, glyph.Advance, glyph.Width)
		}
	}
}

// The BDF glyph box comes from the file and sizes an allocation.
func TestDecodeBDFRejectsOutOfRangeGlyphBox(t *testing.T) {
	for _, box := range []string{"BBX 8 -4 0 0", "BBX -8 4 0 0", "BBX 8 2000000000 0 0", "BBX 65 8 0 0"} {
		source := "STARTFONT 2.1\nSTARTCHAR A\nENCODING 65\nDWIDTH 8 0\n" + box +
			"\nBITMAP\nFF\nENDCHAR\nENDFONT\n"
		if _, err := decodeBDFGlyphs([]byte(source)); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("%s: error = %v", box, err)
		}
	}
}
