//go:build windows

package d3d11

import (
	"bytes"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/gpu/gputest"
	"github.com/egoist/mygo/internal/pacing"
	"github.com/egoist/mygo/internal/scene"
)

// changingScenes calls frame with the steps of random scenes changing a
// little at a time, over an opaque color and a translucent one, each with
// a renderer drawing in part and one drawing whole, both new: each scene
// has an atlas of its own.
func changingScenes(t *testing.T, seeds uint64, frame func(r, whole *Renderer, s *scene.Scene, step int, what string)) {
	for seed := range seeds {
		m := gputest.NewChanging(seed)
		if seed%3 == 2 {
			m.Clear = scene.Color{R: 20, G: 40, B: 200, A: 77}
		}
		s := m.Scene()
		r, err := New(hiddenWindow(t, s.Width, s.Height))
		if err != nil {
			t.Skip("no Direct3D 11:", err)
		}
		if r.ctx1 == 0 {
			r.Release()
			t.Skip("no Direct3D 11.1")
		}
		whole, err := New(hiddenWindow(t, s.Width, s.Height))
		if err != nil {
			t.Fatal(err)
		}
		whole.ctx1 = 0 // never in part
		// No subtests: the windows take their messages on this thread.
		for step := range 30 {
			what := fmt.Sprintf("seed %d", seed)
			if step > 0 {
				what += ", " + m.Change(s)
			}
			frame(r, whole, s, step, what)
		}
		r.Release()
		whole.Release()
	}
}

// TestPartialFramesMatchWhole draws random scenes changing a little at a
// time into a back buffer that keeps what was drawn, as DXGI completes
// one presented in part with the last frame, each frame only where it
// changed, and requires the bytes of each frame drawn whole.
func TestPartialFramesMatchWhole(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	seeds := uint64(20)
	if testing.Short() {
		seeds = 5
	}
	frames, partial := 0, 0
	changingScenes(t, seeds, func(r, whole *Renderer, s *scene.Scene, step int, what string) {
		drawn, err := r.drawFrame(s)
		if err != nil {
			t.Fatal(err)
		}
		r.held = drawn || r.held // as presenting it does
		frames++
		part := "whole"
		switch r.redrew {
		case redrewPart:
			partial++
			part = r.part.String()
		case redrewNothing:
			part = "nothing"
		}
		got, _ := r.readBack(t)
		if err := whole.draw(s); err != nil {
			t.Fatal(err)
		}
		want, _ := whole.readBack(t)
		if !bytes.Equal(got, want) {
			t.Fatalf("step %d (%s), redrew %s: %d bytes differ from the frame drawn whole", step, what, part, differing(got, want))
		}
	})
	if partial < frames/3 {
		t.Errorf("%d frames of %d drawn in part", partial, frames)
	}
}

// TestPresentsInPart presents random scenes changing a little at a time,
// each drawn only where it changed, with that as the dirty rectangle, in a
// window that shows: DXGI copies the rest from the last frame into the
// buffer presented. Once the swap chain flipped again, that buffer, back,
// must hold the frame drawn whole.
func TestPresentsInPart(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	seeds := uint64(6)
	if testing.Short() {
		seeds = 2
	}
	// presented holds the frames presented, drawn whole.
	var presented [][]byte
	partial := 0
	changingScenes(t, seeds, func(r, whole *Renderer, s *scene.Scene, step int, what string) {
		if step == 0 {
			const swShowNoActivate = 4
			user32.NewProc("ShowWindow").Call(r.hwnd, swShowNoActivate)
			presented = presented[:0]
		}
		if err := r.Render(s); err != nil {
			t.Fatal(err)
		}
		switch r.redrew {
		case redrewNothing:
			return // nothing presented: the swap chain did not flip
		case redrewPart:
			partial++
		}
		if err := whole.draw(s); err != nil {
			t.Fatal(err)
		}
		want, _ := whole.readBack(t)
		presented = append(presented, want)
		// The back buffer now holds the frame presented before, as DXGI
		// completed it.
		if n := len(presented); n >= 2 {
			if got, _ := r.readBack(t); !bytes.Equal(got, presented[n-2]) {
				t.Fatalf("step %d (%s): the frame before, presented, differs in %d bytes from it drawn whole", step, what, differing(got, presented[n-2]))
			}
		}
	})
	if partial == 0 {
		t.Error("no frame was presented in part")
	}
}

func differing(a, b []byte) (n int) {
	for i := range a {
		if a[i] != b[i] {
			n++
		}
	}
	return n
}

// TestPartialPresentNeverUsesSyncZeroOrUncapped checks that Present1 with
// dirty rectangles is never combined with sync interval 0, tearing, or an
// uncapped swap chain, while paced lightweight frames still use partial
// redraws with sync interval 1 and uncapped mode still skips unchanged frames.
func TestPartialPresentNeverUsesSyncZeroOrUncapped(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer func(on bool) { pacing.Uncapped = on }(pacing.Uncapped)
	defer func(f func(_, _ time.Duration)) { awaitRefresh = f }(awaitRefresh)
	awaitRefresh = func(_, _ time.Duration) {}
	defer func(ms uintptr) { latencyTimeout = ms }(latencyTimeout)
	latencyTimeout = 20

	type callRec struct {
		sync, flags uintptr
		partial     bool
	}
	var calls []callRec
	defer func(f func(_, _, _ uintptr, _ *presentParameters) uintptr) { presentCall = f }(presentCall)
	origPresent := presentCall
	presentCall = func(sc, sync, flags uintptr, params *presentParameters) uintptr {
		calls = append(calls, callRec{sync: sync, flags: flags, partial: params != nil})
		return origPresent(sc, sync, flags, params)
	}

	// 1. Uncapped mode: never pass dirty rects to Present1, still skip unchanged.
	pacing.Uncapped = true
	m := gputest.NewChanging(1)
	s := m.Scene()
	r, err := New(hiddenWindow(t, s.Width, s.Height))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	if r.ctx1 == 0 {
		r.Release()
		t.Skip("no Direct3D 11.1")
	}
	if err := r.Render(s); err != nil {
		r.Release()
		t.Fatal(err)
	}
	// Mark held as if the window were visible so the partial path is exercised.
	r.held = true
	before := len(calls)
	if err := r.Render(s); err != nil {
		r.Release()
		t.Fatal(err)
	}
	if r.redrew != redrewNothing || len(calls) != before {
		r.Release()
		t.Fatalf("uncapped unchanged frame: redrew %v, presents %d; want redrewNothing, 0", r.redrew, len(calls)-before)
	}
	for range 10 {
		m.Change(s)
		r.held = true
		if err := r.Render(s); err != nil {
			r.Release()
			t.Fatal(err)
		}
	}
	for i, c := range calls {
		if c.partial {
			r.Release()
			t.Fatalf("uncapped present %d used Present1 dirty rects (sync=%d, flags=%#x)", i, c.sync, c.flags)
		}
	}
	r.Release()

	// 2. Paced mode with SetPost and cost.fits(): partial presents must use sync=1, flags=0.
	pacing.Uncapped = false
	calls = calls[:0]
	m = gputest.NewChanging(1)
	s = m.Scene()
	r, err = New(hiddenWindow(t, s.Width, s.Height))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()
	if r.ctx1 == 0 {
		t.Skip("no Direct3D 11.1")
	}
	posted := make(chan func(), 16)
	r.SetPost(func(fn func()) { posted <- fn })
	r.cost.period = 16 * time.Millisecond
	r.cost.estimate = time.Millisecond
	if err := r.Render(s); err != nil {
		t.Fatal(err)
	}
	partialCount := 0
	for range 12 {
		for len(posted) > 0 {
			(<-posted)()
		}
		m.Change(s)
		r.held = true
		r.lat.mu.Lock()
		r.lat.token = true
		r.lat.mu.Unlock()
		if err := r.Render(s); err != nil {
			t.Fatal(err)
		}
		if r.redrew == redrewPart {
			partialCount++
		}
	}
	if partialCount == 0 {
		t.Fatal("paced mode produced no partial frames")
	}
	for i, c := range calls {
		if c.partial && (c.sync != 1 || c.flags != 0) {
			t.Fatalf("paced partial present %d used sync=%d, flags=%#x; want sync=1, flags=0", i, c.sync, c.flags)
		}
	}
}
