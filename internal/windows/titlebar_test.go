//go:build windows && (amd64 || arm64 || loong64)

package windows

import "testing"

// TestCaptionHitTestUnmaximizedResizable verifies that caption buttons only
// respond inside their 36x28 DIP visual pills and yield the top and top-right
// resize edges when the window is unmaximized and resizable (#412).
func TestCaptionHitTestUnmaximizedResizable(t *testing.T) {
	const (
		dpi    = 96
		bw     = int32(captionButtonWidth) // 46
		height = int32(48)
		n      = 3
		width  = bw * n // 138
		border = int32(8)
		corner = int32(resizeCornerSize) // 16
	)
	for _, c := range []struct {
		name       string
		x, y       int32
		wantIdx    int
		wantResize uintptr
	}{
		// Top resize band across all three button cells.
		{"top edge above minimize", 23, 0, -1, htTop},
		{"top edge above maximize", bw + 23, border - 1, -1, htTop},
		{"top edge left of right corner", width - corner - 1, 2, -1, htTop},
		{"top-right corner top strip", width - corner, 0, -1, htTopRight},
		{"top-right exact corner", width - 1, 0, -1, htTopRight},
		// Right margin outside the close button's 36x28 pill (x in [133, 138)).
		{"right margin within corner", width - 1, corner - 1, -1, htTopRight},
		{"right margin below corner", width - 1, corner, -1, htRight},
		{"right margin bottom", width - 2, height - 1, -1, htRight},
		// Inside the 36x28 pills (y in [10, 38), relX in [5, 41)).
		{"minimize center", 23, 24, 0, 0},
		{"maximize center", bw + 23, 24, 1, 0},
		{"close center", 2*bw + 23, 24, 2, 0},
		{"close left edge inside pill", 2*bw + 5, 24, 2, 0},
		{"close right edge inside pill", 2*bw + 40, 24, 2, 0},
		// Outside the visual pills and resize edges -> transparent.
		{"above pill below top border", 23, 8, -1, 0},
		{"left margin before minimize pill", 4, 24, -1, 0},
		{"gap between minimize and maximize", 45, 24, -1, 0},
		{"gap between maximize and close", 2*bw + 4, 24, -1, 0},
		{"below close pill", 2*bw + 23, 39, -1, 0},
		{"rounded corner cut-off of pill", 5, 10, -1, 0},
	} {
		idx, resize := captionHitTest(c.x, c.y, bw, height, dpi, n, true, false, border, corner)
		if idx != c.wantIdx || resize != c.wantResize {
			t.Errorf("%s (%d,%d): got (idx=%d, resize=%d), want (idx=%d, resize=%d)",
				c.name, c.x, c.y, idx, resize, c.wantIdx, c.wantResize)
		}
	}
}

// TestCaptionHitTestDefaultHeightAndHighDPI checks 32 DIP title bars and 150% DPI.
func TestCaptionHitTestDefaultHeightAndHighDPI(t *testing.T) {
	for _, tc := range []struct {
		name           string
		dpi            int
		titleBarHeight int
	}{
		{"32 DIP at 100%", 96, captionHeight},
		{"48 DIP at 150%", 144, 48},
		{"32 DIP at 150%", 144, captionHeight},
	} {
		bw := toPx(captionButtonWidth, tc.dpi)
		h := toPx(tc.titleBarHeight, tc.dpi)
		border := toPx(8, tc.dpi)
		corner := toPx(resizeCornerSize, tc.dpi)
		width := bw * 3

		if idx, r := captionHitTest(width-1, 0, bw, h, tc.dpi, 3, true, false, border, corner); idx != -1 || r != htTopRight {
			t.Errorf("%s: top-right corner got (%d, %d), want (-1, %d)", tc.name, idx, r, htTopRight)
		}
		for i := range 3 {
			if idx, r := captionHitTest(int32(i)*bw+bw/2, h/2, bw, h, tc.dpi, 3, true, false, border, corner); idx != i || r != 0 {
				t.Errorf("%s: button %d center got (%d, %d), want (%d, 0)", tc.name, i, idx, r, i)
			}
		}
	}
}

// TestCaptionHitTestMaximizedFittsLaw verifies that maximized windows have no
// resize borders and keep Fitts'-law top-edge / top-right corner hits on the
// caption buttons.
func TestCaptionHitTestMaximizedFittsLaw(t *testing.T) {
	const (
		dpi    = 96
		bw     = int32(captionButtonWidth)
		height = int32(48)
		n      = 3
		width  = bw * n
		border = int32(8)
		corner = int32(resizeCornerSize)
	)
	for _, c := range []struct {
		name    string
		x, y    int32
		wantIdx int
	}{
		{"exact top-right corner hits close", width - 1, 0, 2},
		{"right edge beside close hits close", width - 1, 24, 2},
		{"top edge above minimize hits minimize", 23, 0, 0},
		{"top edge above maximize hits maximize", bw + 23, 0, 1},
		{"top edge above close hits close", 2*bw + 23, 0, 2},
		{"gap between minimize and maximize misses", 45, 24, -1},
		{"below pills misses", 2*bw + 23, 40, -1},
	} {
		idx, resize := captionHitTest(c.x, c.y, bw, height, dpi, n, false, true, border, corner)
		if idx != c.wantIdx || resize != 0 {
			t.Errorf("%s (%d,%d): got (idx=%d, resize=%d), want (idx=%d, resize=0)",
				c.name, c.x, c.y, idx, resize, c.wantIdx)
		}
	}
}

// TestCaptionHitTestNonResizable verifies unmaximized non-resizable windows
// never return resize hit-test codes while preserving inset pill bounds.
func TestCaptionHitTestNonResizable(t *testing.T) {
	idx, resize := captionHitTest(3*captionButtonWidth-1, 0, captionButtonWidth, 48, 96, 3, false, false, 8, 16)
	if idx != -1 || resize != 0 {
		t.Fatalf("non-resizable top-right corner: got (%d, %d), want (-1, 0)", idx, resize)
	}
	idx, resize = captionHitTest(2*captionButtonWidth+23, 24, captionButtonWidth, 48, 96, 3, false, false, 8, 16)
	if idx != 2 || resize != 0 {
		t.Fatalf("non-resizable close center: got (%d, %d), want (2, 0)", idx, resize)
	}
}

func TestSnapResizeHitTest(t *testing.T) {
	if got := snapResizeHitTest(795, 2, 800, true, false, 8, 16); got != htTopRight {
		t.Fatalf("unmaximized top-right = %d, want %d", got, htTopRight)
	}
	if got := snapResizeHitTest(700, 2, 800, true, false, 8, 16); got != htTop {
		t.Fatalf("unmaximized top = %d, want %d", got, htTop)
	}
	if got := snapResizeHitTest(700, 20, 800, true, false, 8, 16); got != 0 {
		t.Fatalf("unmaximized button interior = %d, want 0", got)
	}
	if got := snapResizeHitTest(795, 2, 800, false, true, 8, 16); got != 0 {
		t.Fatalf("maximized top-right = %d, want 0", got)
	}
}
