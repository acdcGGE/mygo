//go:build windows && (amd64 || arm64 || loong64)

package e2e

import (
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	win "github.com/egoist/mygo/internal/windows"
	"github.com/egoist/mygo/ui"
)

// TestContentWindowDirectManipulationScroll has the surface's
// DirectManipulation viewport move its content by 300 DIPs, animated, as
// its inertia would after a touchpad's flick: the content scrolls by its
// moves, precisely, as far, through the callbacks, the updates at the
// display's refreshes and the reading of the content's transform that a
// touchpad's scrolling goes through, which no test can make (#3201).
func TestContentWindowDirectManipulationScroll(t *testing.T) {
	var frames atomic.Int32
	var scroll ui.ScrollState
	var scrollY atomic.Value
	scrollY.Store(float32(0))
	w := newWindow(t, mygo.WindowOptions{
		Title: "DirectManipulation", Width: 400, Height: 400,
		Content: ui.View(func(c *ui.Context) {
			frames.Add(1)
			ui.Scroll(c).Fill().TrackScroll(&scroll).Children(func() {
				ui.Box(c).Width(400).Height(20000)
			})
			scrollY.Store(scroll.Y)
		}),
	})
	scrolled := func() float32 { return scrollY.Load().(float32) }
	eventually(t, "the native frame built", func() bool { return frames.Load() > 0 })
	viewport := func() (events int, idle, ok bool) {
		mygo.RunOnMain(func() { events, idle, ok = win.TestDirectManipulation(w.NativeHandle()) })
		return events, idle, ok
	}
	var ok bool
	mygo.RunOnMain(func() { ok = win.TestDirectManipulationAnimate(w.NativeHandle(), 300) })
	if !ok {
		t.Fatal("the surface has no DirectManipulation viewport")
	}
	eventually(t, "the viewport's content moved and came to rest", func() bool {
		events, idle, _ := viewport()
		return events > 0 && idle
	})
	eventually(t, "the content scrolled by 300 DIPs", func() bool {
		got := scrolled()
		return got >= 298 && got <= 302
	})
	events, _, _ := viewport()
	t.Logf("scrolled %.2f DIPs in %d events from the viewport", scrolled(), events)
}
