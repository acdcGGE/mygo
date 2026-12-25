//go:build windows && (amd64 || arm64 || loong64)

package windows

import (
	"runtime"
	"slices"
	"testing"
	"unsafe"

	"github.com/egoist/mygo/internal/platform"
)

// TestFullScreenRect checks full screen's frame: as large as the monitor
// without borders, or kept maximized (#757 of MyDouyin), zoomed with its
// borders past each of the monitor's edges alike and no maximize box, so
// that Windows maximizes it over the monitor again, not the work area.
func TestFullScreenRect(t *testing.T) {
	const resizable = wsOverlappedWindow // caption, borders, maximize box
	m := rect{1920, 0, 3840, 1080}       // a monitor right of the primary
	for _, dpi := range []int{96, 144, 192} {
		style, r := fullScreenRect(resizable, 0, m, false, dpi)
		if style&(wsCaption|wsThickFrame|wsMaximize) != 0 || r != m {
			t.Errorf("dpi %d, full screen: style %#x, %+v; want no caption, borders or WS_MAXIMIZE, %+v", dpi, style, r, m)
		}

		style, r = fullScreenRect(resizable, 0, m, true, dpi)
		if style&wsMaximize == 0 || style&wsCaption == wsCaption || style&wsMaximizeBox != 0 || style&wsThickFrame == 0 {
			t.Errorf("dpi %d, kept maximized: style %#x, want WS_MAXIMIZE and the borders, no caption or maximize box", dpi, style)
		}
		b := m.Left - r.Left
		if b <= 0 || m.Top-r.Top != b || r.Right-m.Right != b || r.Bottom-m.Bottom != b {
			t.Errorf("dpi %d, kept maximized: %+v around %+v, want the same border past every edge", dpi, r, m)
		}

		const fixed = wsOverlappedWindow &^ (wsThickFrame | wsMaximizeBox)
		if _, r := fullScreenRect(fixed, 0, m, true, dpi); r != m {
			t.Errorf("dpi %d, kept maximized without borders: %+v, want the monitor %+v", dpi, r, m)
		}
	}
}

// stateHandler records the maximize and restore the app is told of.
type stateHandler struct {
	platform.WindowHandler
	got []string
}

func (h *stateHandler) Maximized()         { h.got = append(h.got, "maximize") }
func (h *stateHandler) Unmaximized()       { h.got = append(h.got, "unmaximize") }
func (h *stateHandler) Minimized()         {}
func (h *stateHandler) Restored()          {}
func (h *stateHandler) Resized()           {}
func (h *stateHandler) Focused()           {}
func (h *stateHandler) Blurred()           {}
func (h *stateHandler) EnteredFullScreen() {}
func (h *stateHandler) LeftFullScreen()    {}

func TestFullScreenRestoresMaximizedFrame(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(u16("STATIC"))), 0, wsOverlappedWindow, 50, 50, 640, 480, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer procDestroyWindow.Call(hwnd)
	w := &window{hwnd: hwnd, b: &Backend{windows: map[uintptr]*window{}}, h: &stateHandler{}, opts: &platform.WindowOptions{}}
	bounds := func() (r rect) {
		if ok, _, err := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
			t.Fatal(err)
		}
		return r
	}
	normal := bounds()
	procShowWindow.Call(hwnd, swShowMaximized)
	maximized := bounds()
	for _, keep := range []bool{false, true} {
		w.SetFullScreenMaximized(keep)
		w.SetFullScreen(true)
		w.SetFullScreen(false)
		if got := bounds(); !w.IsMaximized() || got != maximized {
			t.Fatalf("keep=%v: got %+v, want maximized %+v", keep, got, maximized)
		}
	}
	w.Unmaximize()
	if got := bounds(); got != normal {
		t.Fatalf("restored %+v, want %+v", got, normal)
	}
}

// TestFullScreenZoomedKeepsState sizes a window that full screen keeps
// zoomed: its client area is the monitor its rectangle is on, and the app
// still has it maximized or not as before full screen, whatever WM_SIZE
// says.
func TestFullScreenZoomedKeepsState(t *testing.T) {
	mon, _, _ := procMonitorFromPoint.Call(0, monitorDefaultToPrimary)
	primary := monitorInfo(mon).Monitor
	_, around := fullScreenRect(wsOverlappedWindow, 0, primary, true, 96)

	for _, before := range []uintptr{0, wsMaximize} {
		h := &stateHandler{}
		w := &window{b: &Backend{windows: map[uintptr]*window{}}, h: h, opts: &platform.WindowOptions{}, fullScreen: true, fullZoomed: true}
		w.saved.style = wsOverlappedWindow | before

		var params ncCalcSizeParams
		params.Rgrc[0] = around
		if _, ok := w.message(wmNCCalcSize, 1, uintptr(unsafe.Pointer(&params))); !ok || params.Rgrc[0] != primary {
			t.Errorf("maximized before %v: client area %+v (handled %v), want the monitor %+v", before != 0, params.Rgrc[0], ok, primary)
		}

		w.sized(sizeMaximized) // WM_SIZE of the zoomed window
		if got := w.IsMaximized(); got != (before != 0) {
			t.Errorf("maximized before %v: IsMaximized %v in full screen", before != 0, got)
		}
		var want []string
		if before != 0 {
			want = []string{"maximize"}
		}
		if !slices.Equal(h.got, want) {
			t.Errorf("maximized before %v: told %v, want %v", before != 0, h.got, want)
		}
	}
}
