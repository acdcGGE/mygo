package windows

import "testing"

// paintButton paints one hovered button bw by height pixels at dpi, its
// glyph covering the whole button, and returns its pixels' alpha.
func paintButton(bw, height int32, dpi int, glyph uint32, concealed bool) func(x, y int32) uint8 {
	px := make([]uint32, bw*height)
	cov := make([]uint32, bw*height)
	for i := range cov {
		cov[i] = glyph
	}
	back, fore := rgba{0xFF, 0xFF, 0xFF, 0x1A}, rgba{0xFF, 0xFF, 0xFF, 0xFF}
	buttonPixels(px, cov, bw, 0, bw, height, back, fore, buttonPlate(bw, height, dpi), concealed)
	return func(x, y int32) uint8 { return uint8(px[y*bw+x] >> 24) }
}

// The hover backplate is a rounded rectangle inset in the button: the
// button's corners and edges stay at rest, still taking the mouse, and the
// plate's own corners are cut round (#329).
func TestHoverPlateIsInsetAndRounded(t *testing.T) {
	for _, dpi := range []int{96, 144} {
		const s = 1 // a pixel inside the plate
		bw, height := int32(46*dpi/96), int32(48*dpi/96)
		alpha := paintButton(bw, height, dpi, 0, false)
		p := buttonPlate(bw, height, dpi)
		x0, y0, x1, y1 := int32(p.x0), int32(p.y0), int32(p.x1), int32(p.y1)
		for _, c := range []struct {
			name string
			x, y int32
			want uint8
		}{
			{"button's corner", 0, 0, 1},
			{"button's top edge", bw / 2, 0, 1},
			{"button's left edge", 0, height / 2, 1},
			{"plate's center", bw / 2, height / 2, 0x1A},
			{"plate's left edge", x0 + s, height / 2, 0x1A},
			{"plate's top edge", bw / 2, y0 + s, 0x1A},
			{"plate's top-left corner", x0, y0, 1},
			{"plate's bottom-right corner", x1 - 1, y1 - 1, 1},
		} {
			if got := alpha(c.x, c.y); got != c.want {
				t.Errorf("dpi %d: %s (%d, %d): alpha %#x, want %#x", dpi, c.name, c.x, c.y, got, c.want)
			}
		}
	}
}

// A plate never outgrows its button, as in a title bar lower than it.
func TestHoverPlateFitsTheButton(t *testing.T) {
	p := buttonPlate(46, 20, 96)
	if p.x0 < 0 || p.y0 < 0 || p.x1 > 46 || p.y1 > 20 || 2*p.r > p.y1-p.y0 {
		t.Fatalf("plate %+v outside a 46×20 button", p)
	}
}

// Concealed buttons paint neither glyph nor backplate, and keep the alpha
// that takes the mouse (#350).
func TestConcealedButtonsPaintNothing(t *testing.T) {
	alpha := paintButton(46, 32, 96, 0xFF, true)
	for y := range int32(32) {
		for x := range int32(46) {
			if a := alpha(x, y); a != 1 {
				t.Fatalf("(%d, %d): alpha %#x, want 1", x, y, a)
			}
		}
	}
	if a := paintButton(46, 32, 96, 0xFF, false)(23, 16); a != 0xFF {
		t.Fatalf("shown glyph: alpha %#x, want 0xff", a)
	}
}
