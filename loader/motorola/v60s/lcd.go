package v60s

import (
	"fmt"
	"image"

	"github.com/mirusu400/aram-core/system"
)

// The byte port shares command/data selection with the external handset
// controller. Controller columns 16..111 drive the 96-column internal glass.
type lcd struct {
	controls         *handsetIO
	ram              [10][132]byte
	column, page     byte
	on, inverse, all bool
	contrastParam    bool
	pixelWrites      uint64
}

func (d *lcd) Reset() error {
	controls := d.controls
	*d = lcd{controls: controls}
	return nil
}
func (d *lcd) Read(off uint32, w system.Width) (uint32, error) {
	return 0, fmt.Errorf("unsupported V60s display read at %#x, width %d", off, w)
}
func (d *lcd) Write(off uint32, w system.Width, val uint32) error {
	if off != 0 || w != system.Width8 {
		return fmt.Errorf("unsupported V60s display write at %#x, width %d", off, w)
	}
	v := byte(val)
	if d.controls.values[0]&0x10 != 0 {
		if int(d.page) < len(d.ram) && int(d.column) < len(d.ram[0]) {
			d.ram[d.page][d.column] = v
			if d.page < 8 && d.column >= 16 && d.column < 112 {
				d.pixelWrites += 8
			}
		}
		if int(d.column)+1 < len(d.ram[0]) {
			d.column++
		}
		return nil
	}
	if d.contrastParam {
		d.contrastParam = false
		return nil
	}
	switch {
	case v == 0x81:
		d.contrastParam = true
	case v == 0xe2:
		d.column = 0
		d.page = 0
		d.inverse = false
		d.all = false
		d.on = false
	case v >= 0xb0 && v <= 0xb9:
		d.page = v & 15
	case v <= 0x0f:
		d.column = d.column&0xf0 | v
	case v >= 0x10 && v <= 0x1f:
		d.column = d.column&0x0f | (v&15)<<4
	case v == 0xae || v == 0xaf:
		d.on = v == 0xaf
	case v == 0xa4 || v == 0xa5:
		d.all = v == 0xa5
	case v == 0xa6 || v == 0xa7:
		d.inverse = v == 0xa7
	}
	return nil
}
func (d *lcd) snapshot() *image.RGBA {
	frame := image.NewRGBA(image.Rect(0, 0, 96, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 96; x++ {
			level := byte(255)
			set := d.ram[y/8][16+x]&(1<<uint(y%8)) != 0
			if d.on && (d.all || set != d.inverse) {
				level = 0
			}
			idx := frame.PixOffset(x, y)
			frame.Pix[idx] = level
			frame.Pix[idx+1] = level
			frame.Pix[idx+2] = level
			frame.Pix[idx+3] = 255
		}
	}
	return frame
}
