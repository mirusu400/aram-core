package compallcd

import (
	"fmt"
	"image"
	"image/color"
)

type panel struct {
	gram                         *image.RGBA
	colors                       map[color.RGBA]int
	covered                      int
	writes                       uint64
	on, sleep, inverse, complete bool
	x0, y0, x1, y1, x, y         int
	command                      byte
	params                       [3]byte
	count                        int
	packet                       [3]byte
	bytes                        int
	packed444                    bool
}

func (p *panel) transfer(model string, word uint16) error {
	v := byte(word)
	if word&0x100 == 0 {
		p.command, p.count, p.bytes = v, 0, 0
		if model == "C155" {
			switch v {
			case 0x5c:
				if !p.packed444 {
					return fmt.Errorf("unsupported SSD1783 pixel mode")
				}
				p.x, p.y = p.x0, p.y0
			case 0xaf:
				p.on = true
			case 0xae:
				p.on = false
			case 0x94:
				p.sleep = false
			case 0x95:
				p.sleep = true
			case 0xa6:
				p.inverse = false
			case 0xa7:
				p.inverse = true
			}
		}
		return nil
	}
	if model == "C155" {
		return p.ssdData(v)
	}
	return p.tdData(v)
}

func (p *panel) tdData(v byte) error {
	// A TD014 command consumes one register byte. Extra data following
	// window/cursor registers is the big-endian RGB565 stream.
	if p.count == 0 {
		p.count = 1
		switch p.command {
		case 0x10:
			p.x0 = int(v)
		case 0x11:
			p.y0 = int(v)
		case 0x12:
			p.x1 = int(v)
		case 0x13:
			p.y1 = int(v)
		case 0x14:
			p.x = int(v)
		case 0x15:
			p.y = int(v)
		case 0x31:
			p.on = v&1 != 0
		}
		return nil
	}
	if p.command < 0x10 || p.command > 0x17 {
		return nil
	}
	if p.bytes == 0 {
		p.packet[0], p.bytes = v, 1
		return nil
	}
	p.bytes = 0
	rgb := uint16(p.packet[0])<<8 | uint16(v)
	r, g, b := byte(rgb>>11), byte(rgb>>5)&63, byte(rgb)&31
	return p.pixel(color.RGBA{R: r<<3 | r>>2, G: g<<2 | g>>4, B: b<<3 | b>>2, A: 255})
}

func (p *panel) ssdData(v byte) error {
	if p.command == 0x5c {
		// Three bytes represent two RGB444 pixels. Both occupy one
		// controller column in this mode.
		p.packet[p.bytes] = v
		p.bytes++
		if p.bytes < 3 {
			return nil
		}
		p.bytes = 0
		a, b, c := p.packet[0], p.packet[1], p.packet[2]
		if err := p.pixel(color.RGBA{R: (a >> 4) * 17, G: (a & 15) * 17, B: (b >> 4) * 17, A: 255}); err != nil {
			return err
		}
		return p.pixel(color.RGBA{R: (b & 15) * 17, G: (c >> 4) * 17, B: (c & 15) * 17, A: 255})
	}
	if p.count >= len(p.params) {
		return nil
	}
	p.params[p.count] = v
	p.count++
	switch p.command {
	case 0x15:
		if p.count == 2 {
			p.x0, p.x1 = int(p.params[0])*2, int(v)*2+1
		}
	case 0x75:
		if p.count == 2 {
			p.y0, p.y1 = int(p.params[0]), int(v)
		}
	case 0xbc:
		if p.count == 3 {
			p.packed444 = p.params == [3]byte{0, 0, 2}
			if !p.packed444 {
				return fmt.Errorf("unsupported SSD1783 display configuration %x", p.params)
			}
		}
	}
	return nil
}

func (p *panel) pixel(c color.RGBA) error {
	if p.x < p.x0 || p.x > p.x1 || p.y < p.y0 || p.y > p.y1 || !image.Pt(p.x, p.y).In(p.gram.Rect) {
		return fmt.Errorf("LCD pixel (%d,%d) outside visible window (%d,%d)-(%d,%d)", p.x, p.y, p.x0, p.y0, p.x1, p.y1)
	}
	old := p.gram.RGBAAt(p.x, p.y)
	if old != c {
		if old.A == 0 {
			p.covered++
		} else {
			p.colors[old]--
			if p.colors[old] == 0 {
				delete(p.colors, old)
			}
		}
		p.colors[c]++
		p.gram.SetRGBA(p.x, p.y, c)
	}
	p.writes++
	p.complete = p.x == p.x1 && p.y == p.y1
	p.x++
	if p.x > p.x1 {
		p.x = p.x0
		p.y++
		if p.y > p.y1 {
			p.y = p.y0
		}
	}
	return nil
}
