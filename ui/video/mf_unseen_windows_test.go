//go:build windows && (amd64 || arm64)

package video

import (
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// A video that played on while no window asked it for pictures shows
// them again at once as one does, from where its time is: not ticked
// meanwhile, Media Foundation's decoder stood, and a video without sound,
// as the picture of sound played apart, showed none again (#372, #313).
func TestUnseenVideoShowsOnAgain(t *testing.T) {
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
	time.Sleep(4 * time.Second) // out of sight: no frame asks
	from := e.Position()
	if from < 4*time.Second {
		t.Fatalf("at %v after 5 s of play, want past 4 s", from)
	}
	n := show(2 * time.Second)
	if to := e.Position(); n < 30 || to-from < 1500*time.Millisecond {
		t.Errorf("shown again for 2 s: %d pictures, from %v to %v; want 30 or more, and 1.5 s on", n, from, to)
	}
}
