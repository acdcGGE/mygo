//go:build windows && (amd64 || arm64 || loong64)

package video

import (
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

// A playing video no window asks for pictures stops ticking past unseenGrace
// so DXVA hardware decoding goes idle (#372), and resumes at full rate when
// Frame is called again (#313).
func TestUnseenVideoStopsTickingAndShowsOnAgain(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	path, err := filepath.Abs("testdata/picture12s.mp4")
	if err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	en, err := newEngine(source{url: fileURL(path), path: path})
	if err != nil {
		t.Fatal(err)
	}
	e := en.(*mfEngine)
	defer e.Close()
	var dormantHits atomic.Int32
	e.setOnUnseen(func() { dormantHits.Add(1) })
	e.SetMuted(true)
	e.Play()
	show := func(d time.Duration) (pictures int) {
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(16 * time.Millisecond) {
			if _, changed, _ := e.Frame(time.Now()); changed {
				pictures++
			}
		}
		return pictures
	}
	if n := show(time.Second); n == 0 {
		t.Fatal("no picture at the start")
	}
	// Wait past unseenGrace (2s) so the engine enters dormant power-save.
	time.Sleep(unseenGrace + 600*time.Millisecond)
	if !e.unseenNow() {
		t.Fatalf("engine did not enter unseen power-save after %v", unseenGrace+600*time.Millisecond)
	}
	ticksAtSleep := e.unseenTicks.Load()
	time.Sleep(1500 * time.Millisecond)
	if got := e.unseenTicks.Load(); got != ticksAtSleep {
		t.Fatalf("unseenTicks kept growing while dormant: %d -> %d", ticksAtSleep, got)
	}
	if dormantHits.Load() == 0 {
		t.Fatalf("onUnseen callback did not fire on entering dormant")
	}

	// Simulate restoring the window and aligning to the external audio clock.
	e.Seek(6 * time.Second)
	n := show(2 * time.Second)
	if e.unseenNow() {
		t.Fatal("engine stayed dormant after Frame resumed")
	}
	if to := e.Position(); n < 30 || to < 7500*time.Millisecond {
		t.Errorf("shown again for 2 s: %d pictures, position %v; want >= 30 and >= 7.5 s", n, to)
	}
}

// An audio+video single stream keeps playing audio while dormant (0 ticks
// past unseenGrace) and recovers full frame rate when Frame resumes (#372, #313).
func TestUnseenAudioVideoStopsTickingAndRecovers(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	path, err := filepath.Abs("testdata/rgb.mp4")
	if err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	en, err := newEngine(source{url: fileURL(path), path: path})
	if err != nil {
		t.Fatal(err)
	}
	e := en.(*mfEngine)
	defer e.Close()
	e.SetVolume(0.01)
	e.SetMuted(false)
	e.SetLoop(true)
	e.Play()
	show := func(d time.Duration) (pictures int) {
		for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(16 * time.Millisecond) {
			if _, changed, _ := e.Frame(time.Now()); changed {
				pictures++
			}
		}
		return pictures
	}
	if n := show(500 * time.Millisecond); n == 0 {
		t.Fatal("no picture at the start")
	}
	time.Sleep(unseenGrace + 600*time.Millisecond)
	if !e.unseenNow() {
		t.Fatalf("audio+video engine did not enter unseen power-save")
	}
	ticksAtSleep := e.unseenTicks.Load()
	time.Sleep(1500 * time.Millisecond)
	if got := e.unseenTicks.Load(); got != ticksAtSleep {
		t.Fatalf("audio+video unseenTicks kept growing while dormant: %d -> %d", ticksAtSleep, got)
	}
	// Resume Frame: rgb.mp4 is 10fps, expect >= 12 pictures over 2 seconds.
	if n := show(2 * time.Second); n < 12 {
		t.Errorf("audio+video resumed for 2 s: %d pictures, want >= 12", n)
	}
}
