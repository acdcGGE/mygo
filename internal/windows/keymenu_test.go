//go:build windows && (amd64 || arm64 || loong64)

package windows

import (
	"testing"

	"github.com/egoist/mygo/internal/platform"
)

// TestAltAloneWithoutMenuBar releases Alt, or F10, in a window without a
// menu bar: DefWindowProc never gets the SC_KEYMENU, whose loop in the
// unseen window menu would eat the wheel and the keys (#743 of MyDouyin).
// Alt and Space still open the window menu, and Alt and a letter, and the
// other system commands, still reach DefWindowProc.
func TestAltAloneWithoutMenuBar(t *testing.T) {
	w := &window{b: &Backend{windows: map[uintptr]*window{}}, opts: &platform.WindowOptions{}}
	for _, c := range []struct {
		name    string
		wp, lp  uintptr
		handled bool
	}{
		{"Alt or F10 alone", scKeyMenu, 0, true},
		{"Alt+Space", scKeyMenu, ' ', false},
		{"Alt+letter", scKeyMenu, 'v', false},
		{"Alt+F4", scClose, 0, false},
	} {
		if _, handled := w.message(wmSysCommand, c.wp, c.lp); handled != c.handled {
			t.Errorf("%s: handled %v, want %v", c.name, handled, c.handled)
		}
	}
}
