package f3

import (
	"image"
	"image/color"
	"image/draw"
)

// Pins are numbered bank*24+bit, in A0,A2,A4,A6,E0,E2,E4,E6 order.
// Within each 14-segment digit, pin order is A,B,C,D,E,F,G,H,J,K,L,M,N,P.
// The eight-segment row joins the six diagonal/vertical inner strokes on G
// and both middle horizontal strokes on H. These are physical connections
// measured on the panel, not a character set or a guest text renderer.
var epaperUpper = [6][14]uint8{
	{75, 69, 56, 64, 65, 70, 71, 74, 73, 59, 55, 54, 61, 63},
	{80, 29, 31, 43, 92, 84, 50, 48, 17, 21, 25, 42, 46, 45},
	{72, 12, 10, 15, 40, 33, 36, 11, 14, 28, 27, 24, 32, 34},
	{175, 161, 162, 170, 98, 3, 179, 174, 173, 167, 163, 171, 186, 99},
	{109, 141, 142, 144, 152, 148, 97, 105, 101, 188, 184, 164, 160, 180},
	{114, 115, 136, 137, 132, 120, 118, 116, 119, 123, 128, 126, 130, 122},
}
var epaperLower = [6][8]uint8{
	{68, 76, 49, 88, 53, 52, 60, 62},
	{13, 37, 41, 39, 1, 47, 35, 5},
	{16, 7, 4, 6, 23, 26, 19, 18},
	{182, 166, 165, 178, 183, 185, 169, 181},
	{146, 143, 145, 172, 156, 158, 168, 176},
	{133, 135, 131, 121, 138, 117, 129, 127},
}

// This drawing is an independent schematic of the measured electrodes.
// Each pixel records a pin index; the photograph itself is not used.
var epaperGeometry = makeEPaperGeometry()

type electrodeStroke struct{ x0, y0, x1, y1 int }

func makeEPaperGeometry() *image.Gray {
	g := image.NewGray(image.Rect(0, 0, 200, 248))
	// Bank E2 bit 20 drives the backing of the two lower-right digits.
	draw.Draw(g, image.Rect(136, 124, 197, 177), image.NewUniform(color.Gray{140}), image.Point{}, draw.Src)
	strokes := [...]electrodeStroke{
		{3, 0, 17, 0}, {20, 3, 20, 16}, {20, 21, 20, 34}, {3, 37, 17, 37},
		{0, 21, 0, 34}, {0, 3, 0, 16}, {4, 4, 9, 16}, {10, 3, 10, 15},
		{16, 4, 11, 16}, {12, 18, 18, 18}, {11, 21, 16, 33}, {10, 22, 10, 34},
		{9, 21, 4, 33}, {2, 18, 8, 18},
	}
	lowerStroke := [...]int{0, 1, 2, 3, 4, 5, 6, 6, 6, 7, 6, 6, 6, 7}
	for col, x := range [...]int{11, 42, 74, 105, 139, 169} {
		for i, s := range strokes {
			electrodeLine(g, epaperUpper[col][i], x, 81, s, 1)
			electrodeLine(g, epaperLower[col][lowerStroke[i]], x, 131, s, 1)
		}
	}
	// Punctuation and navigation triangles physically flank the text.
	rect := func(pin uint8, r image.Rectangle) {
		draw.Draw(g, r, image.NewUniform(color.Gray{pin}), image.Point{}, draw.Src)
	}
	rect(8, image.Rect(98, 91, 101, 95))
	rect(8, image.Rect(98, 108, 101, 112))
	rect(153, image.Rect(129, 167, 133, 171))
	electrodeLine(g, 30, 0, 0, electrodeStroke{65, 160, 68, 144}, 1)
	electrodeLine(g, 30, 0, 0, electrodeStroke{128, 160, 131, 144}, 1)
	triangle := func(pin uint8, x, y, dx, dy int) {
		for i := 0; i < 5; i++ {
			s := i / 2
			if dx == 0 {
				rect(pin, image.Rect(x-s, y+dy*i, x+s+1, y+dy*i+1))
			} else {
				rect(pin, image.Rect(x+dx*i, y-s, x+dx*i+1, y+s+1))
			}
		}
	}
	triangle(77, 100, 72, 0, 1)
	triangle(187, 100, 185, 0, -1)
	triangle(67, 2, 102, 1, 0)
	triangle(124, 197, 102, -1, 0)
	triangle(66, 2, 200, 1, 0)
	triangle(134, 197, 200, -1, 0)
	// Signal and battery bars fill outward from the antenna/battery symbol.
	for i, pin := range [...]uint8{90, 91, 89, 86} {
		top := 11 - 2*i
		rect(pin, image.Rect(2+i*9, top, 10+i*9, top+18))
	}
	for i, pin := range [...]uint8{104, 107, 106, 108} {
		top := 5 + 2*i
		rect(pin, image.Rect(160+i*9, top, 168+i*9, top+18))
	}
	electrodeLine(g, 87, 0, 0, electrodeStroke{43, 16, 47, 23}, 1)
	electrodeLine(g, 87, 0, 0, electrodeStroke{51, 16, 47, 23}, 1)
	electrodeLine(g, 87, 0, 0, electrodeStroke{43, 16, 51, 16}, 1)
	rect(155, image.Rect(151, 11, 157, 22))
	rect(155, image.Rect(153, 9, 155, 11))
	// Positions follow the photographed glass. The shapes are independent
	// schematics; each is driven by one measured SSD1621 output.
	phone := []string{
		".#####.", "##...##", "#.###.#", "#.#.#.#", "#.###.#", "#.....#",
		"#..#..#", "#.#.#.#", "#..#..#", "#.#.#.#", ".#####.",
	}
	electrodeIcon(g, 79, image.Rect(4, 40, 23, 76), phone)     // A6:7 status phone
	electrodeIcon(g, 38, image.Rect(55, 184, 74, 220), phone)  // A2:14 call action
	electrodeIcon(g, 82, image.Rect(43, 36, 61, 53), []string{ // A6:10 home
		"...#...", "..###..", ".#####.", "#######", ".##.##.", ".##.##.",
	})
	electrodeIcon(g, 83, image.Rect(25, 59, 40, 74), []string{ // A6:11 mute
		"##...##", ".##.##.", "..###..", "..###..", ".##.##.", "##...##",
	})
	electrodeIcon(g, 159, image.Rect(116, 53, 134, 78), []string{ // E4:15 lock
		"..###..", ".#...#.", ".#...#.", "#######", "###.###", "###.###", "#######",
	})
	electrodeIcon(g, 149, image.Rect(160, 40, 176, 56), []string{ // E4:5 status clock
		"..###..", ".#.#.#.", "#..#..#", "#..##.#", "#.....#", ".#...#.", "..###..",
	})
	electrodeIcon(g, 44, image.Rect(30, 191, 52, 216), []string{ // A2:20 message
		"...#...", "..#.#..", ".#...#.", "#######", "##...##", "#.#.#.#", "#..#..#", "#######",
	})
	return g
}

func electrodeIcon(g *image.Gray, pin uint8, bounds image.Rectangle, rows []string) {
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		row := rows[(y-bounds.Min.Y)*len(rows)/bounds.Dy()]
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if row[(x-bounds.Min.X)*len(row)/bounds.Dx()] == '#' {
				g.SetGray(x, y, color.Gray{pin})
			}
		}
	}
}

func electrodeLine(g *image.Gray, pin uint8, x, y int, s electrodeStroke, radius int) {
	dx, dy := s.x1-s.x0, s.y1-s.y0
	steps := max(max(dx, -dx), max(dy, -dy))
	for i := 0; i <= steps; i++ {
		cx, cy := x+s.x0+dx*i/steps, y+s.y0+dy*i/steps
		for v := -radius; v <= radius; v++ {
			for u := -radius; u <= radius; u++ {
				if u*u+v*v <= radius*radius {
					g.SetGray(cx+u, cy+v, color.Gray{pin})
				}
			}
		}
	}
}

// Snapshot reconstructs the known electrode geometry after a guest refresh.
// The returned image is independent of controller state. A nil image means
// no complete guest bank set has ever been refreshed.
func (d *epaperSPI) Snapshot() *image.RGBA {
	if d.panel.refreshes == 0 {
		return nil
	}
	g := epaperGeometry
	im := image.NewRGBA(g.Bounds())
	shades := [2]uint8{255, 0}
	for i, pin := range g.Pix {
		v := shades[(d.panel.shown[pin/24]>>(pin%24))&1]
		im.Pix[i*4], im.Pix[i*4+1], im.Pix[i*4+2], im.Pix[i*4+3] = v, v, v, 255
	}
	return im
}

// Unplaced returns driven, non-background electrodes whose shapes are not
// reconstructed. Ten unconnected SSD1621 outputs never contribute to the glass.
func (d *epaperSPI) Unplaced() [8]uint32 {
	if d.panel.refreshes == 0 {
		return [8]uint32{}
	}
	banks := d.panel.shown
	if banks[0]&1 != 0 {
		for i := range banks {
			banks[i] = ^banks[i] & 0xffffff
		}
	}
	for _, pin := range epaperGeometry.Pix {
		banks[pin/24] &^= 1 << (pin % 24)
	}
	banks[3] &^= 0xe00000
	banks[4] &^= 0xd1
	banks[7] &^= 0xe00000
	return banks
}

// hasContent ignores a uniform clear and unconnected chip outputs.
func (d *epaperSPI) hasContent() bool {
	if d.panel.refreshes == 0 {
		return false
	}
	background := d.panel.shown[0] & 1
	for _, pin := range epaperGeometry.Pix {
		if d.panel.shown[pin/24]>>(pin%24)&1 != background {
			return true
		}
	}
	return false
}

func (d *epaperSPI) Refreshes() uint64 { return d.panel.refreshes }
func (d *epaperSPI) Banks() [8]uint32  { return d.panel.shown }
