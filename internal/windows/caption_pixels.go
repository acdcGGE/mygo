package windows

import "math"

// The pixels of the window controls of a window with a hidden title bar
// (titlebar.go), apart from Windows so that they are tested everywhere.

// rgba is a color with straight alpha.
type rgba struct{ r, g, b, a uint8 }

// restBack is the backplate of a button at rest: all but transparent, which
// keeps the buttons' window taking the mouse there.
var restBack = rgba{0, 0, 0, 1}

// over lays a glyph color of coverage cov (0 to 255) over a backplate, and
// returns the premultiplied BGRA pixel that UpdateLayeredWindow takes.
func over(fore rgba, cov uint32, back rgba) uint32 {
	fa := uint32(fore.a) * cov / 255
	ba := uint32(back.a) * (255 - fa) / 255
	channel := func(f, b uint8) uint32 { return (uint32(f)*fa + uint32(b)*ba) / 255 }
	return (fa+ba)<<24 | channel(fore.r, back.r)<<16 | channel(fore.g, back.g)<<8 | channel(fore.b, back.b)
}

// A button's backplate on hover and press is a rounded rectangle inset in
// it, centered on its glyph, not the whole button, which keeps its size:
// plateWidth by plateHeight DIPs at most, with corners of plateRadius.
const (
	plateWidth  = 36
	plateHeight = 28
	plateRadius = 6
)

// plate is the rounded rectangle of a backplate, in pixels from the top-left
// corner of its button.
type plate struct{ x0, y0, x1, y1, r float64 }

// buttonPlate returns the backplate of a button bw by height pixels at dpi.
func buttonPlate(bw, height int32, dpi int) plate {
	s := float64(dpi) / 96
	w, h := min(plateWidth*s, float64(bw)), min(plateHeight*s, float64(height))
	x0, y0 := (float64(bw)-w)/2, (float64(height)-h)/2
	return plate{x0, y0, x0 + w, y0 + h, min(plateRadius*s, w/2, h/2)}
}

// cover returns how much of the pixel at x, y the plate covers, 0 to 1,
// smoothed over a pixel at its edges.
func (p plate) cover(x, y int32) float64 {
	cx, cy := float64(x)+0.5, float64(y)+0.5
	// How far the pixel's center is outside the rounded rectangle: from the
	// rectangle its corners' centers make, less the radius.
	dx := max(p.x0+p.r-cx, 0, cx-(p.x1-p.r))
	dy := max(p.y0+p.r-cy, 0, cy-(p.y1-p.r))
	return min(max(0.5-(math.Hypot(dx, dy)-p.r), 0), 1)
}

// buttonPixels paints a button in the columns x0 to x1 of px, rows width
// pixels long and height of them: its glyph, whose coverage is the low byte
// of glyph's pixels, in fore, over the backplate back inside pl, at rest
// outside it. A concealed button paints nothing but the rest backplate,
// which still takes the mouse.
func buttonPixels(px, glyph []uint32, width, x0, x1, height int32, back, fore rgba, pl plate, concealed bool) {
	for y := range height {
		row := y * width
		for x := x0; x < x1; x++ {
			if concealed {
				px[row+x] = over(fore, 0, restBack)
				continue
			}
			b := restBack
			if back.a > restBack.a {
				if cov := pl.cover(x-x0, y); cov > 0 {
					b = back
					b.a = max(restBack.a, uint8(math.Round(float64(back.a)*cov)))
				}
			}
			px[row+x] = over(fore, glyph[row+x]&0xFF, b)
		}
	}
}
