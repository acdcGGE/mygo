//go:build linux && !android && (amd64 || arm64 || loong64)

package linux

import (
	"testing"

	"github.com/egoist/mygo/internal/platform"
)

// A clipboard read can run GTK's idle sources before the frame returns.
// A source retrying Close or Hide then starves the clipboard reply.
func TestNestedLoopDuringDraw(t *testing.T) {
	saved := gIdleAddFull
	defer func() { gIdleAddFull = saved }()
	for name, request := range map[string]func(*window){"close": (*window).Close, "hide": (*window).Hide} {
		t.Run(name, func(t *testing.T) {
			w := &window{opts: &platform.WindowOptions{}}
			w.surface = &surface{w: w, ticking: true}
			queued := 0
			gIdleAddFull = func(_ int32, _, _, _ ptr) uint32 {
				queued++
				return 1
			}
			request(w)
			request(w)
			w.surface.afterDraw() // an inner draw returned, still ticking
			if queued != 0 {
				t.Fatal("queued idle work while GTK is still drawing")
			}
			w.surface.ticking = false
			w.surface.afterDraw()
			w.surface.afterDraw()
			if queued != 1 {
				t.Fatalf("queued %d idle sources, want one", queued)
			}
		})
	}
}
