package ui

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/media"
)

type blockingCloseEngine struct {
	mu           sync.Mutex
	wake         func()
	closeStarted chan struct{}
	allowClose   chan struct{}
	closeCount   atomic.Int32
	touchedAfter atomic.Int32
	closing      atomic.Bool
}

func (e *blockingCloseEngine) SetWake(wake func()) {
	e.mu.Lock()
	e.wake = wake
	e.mu.Unlock()
}

func (e *blockingCloseEngine) noteTouch() {
	if e.closing.Load() {
		e.touchedAfter.Add(1)
	}
}

func (e *blockingCloseEngine) Frame(time.Time) (media.Picture, bool, bool) {
	e.noteTouch()
	return media.Picture{}, false, false
}
func (e *blockingCloseEngine) Interval() time.Duration       { e.noteTouch(); return 16 * time.Millisecond }
func (e *blockingCloseEngine) State() (media.State, error)   { e.noteTouch(); return media.Ready, nil }
func (e *blockingCloseEngine) Size() (int, int)              { e.noteTouch(); return 640, 360 }
func (e *blockingCloseEngine) Duration() time.Duration       { e.noteTouch(); return 10 * time.Second }
func (e *blockingCloseEngine) Position() time.Duration       { e.noteTouch(); return 2 * time.Second }
func (e *blockingCloseEngine) Play()                         { e.noteTouch() }
func (e *blockingCloseEngine) Pause()                        { e.noteTouch() }
func (e *blockingCloseEngine) Seek(time.Duration)            { e.noteTouch() }
func (e *blockingCloseEngine) SetLoop(bool)                  { e.noteTouch() }
func (e *blockingCloseEngine) SetRate(float64)               { e.noteTouch() }
func (e *blockingCloseEngine) SetVolume(float64)             { e.noteTouch() }
func (e *blockingCloseEngine) SetMuted(bool)                 { e.noteTouch() }

func (e *blockingCloseEngine) Close() error {
	e.closing.Store(true)
	if e.closeCount.Add(1) == 1 {
		close(e.closeStarted)
	}
	<-e.allowClose
	return nil
}

// TestVideoPlayerDetachAsyncClose checks that Detach disconnects the engine
// immediately on the UI thread so sweepVideos and subsequent UI calls never
// race with a slow background engine Close.
func TestVideoPlayerDetachAsyncClose(t *testing.T) {
	eng := &blockingCloseEngine{
		closeStarted: make(chan struct{}),
		allowClose:   make(chan struct{}),
	}
	p := NewEngineVideoPlayer(eng)
	p.SetMuted(true)

	showVideo := true
	tt, _ := videoTester(p, &showVideo)
	tt.Frame()

	release := p.Detach()
	if release == nil {
		t.Fatal("Detach() = nil, want cleanup func")
	}
	if eng.closeCount.Load() != 0 {
		t.Fatalf("Detach() closed engine synchronously: count=%d", eng.closeCount.Load())
	}
	eng.mu.Lock()
	wake := eng.wake
	eng.mu.Unlock()
	if wake != nil {
		t.Fatal("Detach() did not clear wake callback")
	}
	if again := p.Detach(); again != nil {
		t.Fatal("second Detach() != nil")
	}
	p.Close() // must be a no-op after Detach

	done := make(chan struct{})
	go func() {
		release()
		release() // idempotent
		close(done)
	}()
	<-eng.closeStarted

	// Drive sweepVideos (the frame after removing Video) and every control
	// method while Close() is blocked on the background goroutine.
	showVideo = false
	tt.Frame()
	p.Play()
	p.Pause()
	_ = p.Playing()
	_ = p.Ended()
	_ = p.Buffering()
	_ = p.Err()
	if d := p.Duration(); d != 0 {
		t.Fatalf("Duration() after Detach = %v, want 0", d)
	}
	if pos := p.Position(); pos != 0 {
		t.Fatalf("Position() after Detach = %v, want 0", pos)
	}
	p.Seek(time.Second)
	p.SetLoop(true)
	p.SetRate(1.5)
	p.SetVolume(0.5)
	p.SetMuted(false)

	close(eng.allowClose)
	<-done

	if got := eng.closeCount.Load(); got != 1 {
		t.Fatalf("Close() called %d times, want 1", got)
	}
	if got := eng.touchedAfter.Load(); got != 0 {
		t.Fatalf("engine methods called %d times after Detach", got)
	}
}
