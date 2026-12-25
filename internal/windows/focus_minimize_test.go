//go:build windows && (amd64 || arm64 || loong64)

package windows

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/internal/platform"
)

// focusHandler records the focus and the state changes the app is told of.
type focusHandler struct {
	platform.WindowHandler
	got []string
}

func (h *focusHandler) Focused()     { h.got = append(h.got, "focus") }
func (h *focusHandler) Blurred()     { h.got = append(h.got, "blur") }
func (h *focusHandler) Minimized()   { h.got = append(h.got, "minimize") }
func (h *focusHandler) Restored()    { h.got = append(h.got, "restore") }
func (h *focusHandler) Maximized()   {}
func (h *focusHandler) Unmaximized() {}
func (h *focusHandler) Resized()     {}

// TestMinimizedLosesFocus minimizes an active window that Windows leaves
// active, with no WM_ACTIVATE, as it does when no other window takes the
// activation: the app is told the window lost the focus, and that it has it
// again once restored, each once also where WM_ACTIVATE comes too (#744 of
// MyDouyin).
func TestMinimizedLosesFocus(t *testing.T) {
	h := &focusHandler{}
	w := &window{h: h}
	activate := func(active bool) { w.active = active; w.syncFocus() }

	activate(true)
	w.sized(sizeMinimized) // still active, the foreground window
	w.sized(sizeRestored)
	w.sized(sizeMinimized)
	activate(false) // another window took the activation after all
	activate(true)  // the taskbar button: active, still minimized
	w.sized(sizeRestored)
	activate(false)
	w.sized(sizeMinimized) // minimized while another app is in front
	w.sized(sizeRestored)

	want := []string{"focus", "minimize", "blur", "restore", "focus", "minimize", "blur", "restore", "focus", "blur", "minimize", "restore"}
	if !slices.Equal(h.got, want) {
		t.Errorf("told %v\nwant %v", h.got, want)
	}
}
