package ui

import (
	"testing"

	"github.com/egoist/mygo/internal/platform"
)

// Windows asks before the next frame whether to send the letter to its menu.
func TestAltShortcutTakesKeyBeforeItsFrame(t *testing.T) {
	var calls int
	tt := NewTester(func(c *Context) {
		c.OnShortcut(Alt, KeyR, func() { calls++ })
		c.OnWindowShortcut(Alt|Shift, KeyT, func() { calls++ })
		Text(c, "video")
	}, 100, 50)
	for _, tc := range []struct {
		mods Modifiers
		key  Key
		want bool
	}{
		{Alt, KeyR, true},
		{Alt | Shift, KeyT, true},
		{Alt, KeyV, false},
		{Alt, KeySpace, false},
		{Alt, KeyF4, false},
		{Ctrl | Alt, KeyR, false},
	} {
		ev := platform.SurfaceEvent{Kind: platform.KeyPressed, Mods: platform.Modifiers(tc.mods), Key: platform.Key(tc.key)}
		taken := tt.rt.event(ev)
		before := calls
		tt.Frame()
		if taken != tc.want || (calls == before+1) != tc.want {
			t.Errorf("%v+%v: taken %v, actions %d, want both %v", tc.mods, tc.key, taken, calls-before, tc.want)
		}
	}
}
