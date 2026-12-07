//go:build windows

package d3d11

import (
	"runtime"
	"syscall"
	"testing"
	"weak"

	"github.com/egoist/mygo/internal/gpu/d3d11/device"
	"github.com/egoist/mygo/internal/scene"
)

func TestIdleReleasesCollectedImages(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()
	live := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	stale := scene.NewImageRGBA(16, 16, make([]byte, 16*16*4))
	liveID, staleID := live.ID(), stale.ID()
	if r.imageView(live) == 0 || r.imageView(stale) == 0 {
		t.Fatal("could not upload both images")
	}
	liveTexture := r.images[liveID]
	staleSource := weak.Make(stale)
	stale = nil
	runtime.GC()
	if staleSource.Value() != nil {
		t.Fatal("texture cache retains the source image")
	}
	r.TrimIdleImages()
	if r.images[staleID] != nil {
		t.Error("idle renderer retains the collected image's texture")
	}
	if r.images[liveID] != liveTexture || r.imageView(live) != liveTexture.srv {
		t.Error("idle cleanup replaced the texture of a live image")
	}
	runtime.KeepAlive(live)
}

func TestIdleReleasesCollectedSharedSurfaces(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r, err := New(hiddenWindow(t, 64, 64))
	if err != nil {
		t.Skip("no Direct3D 11:", err)
	}
	defer r.Release()

	dev, ctx, _, err := device.New()
	if err != nil {
		t.Fatal(err)
	}
	defer free(&dev)
	defer free(&ctx)

	pix := make([]byte, 16*16*4)
	hLive := newSharedTexture(t, dev, ctx, 16, 16, pix)
	defer syscall.CloseHandle(syscall.Handle(hLive))
	hStale := newSharedTexture(t, dev, ctx, 16, 16, pix)
	defer syscall.CloseHandle(syscall.Handle(hStale))

	live := &scene.Surface{Format: scene.SurfaceBGRA, Native: hLive, NativeID: 101}
	stale := &scene.Surface{Format: scene.SurfaceBGRA, Native: hStale, NativeID: 102}
	if r.sharedView(live) == 0 || r.sharedView(stale) == 0 {
		r.releaseShared()
		t.Fatal("could not open both shared textures")
	}
	r.releaseShared()

	staleRef := weak.Make(stale)
	stale = nil
	runtime.GC()
	if staleRef.Value() != nil {
		t.Fatal("shared texture cache retains the surface")
	}
	r.TrimIdleImages()
	if r.video.shared[102] != nil {
		t.Error("idle renderer retains the collected shared texture")
	}
	if r.video.shared[101] == nil {
		t.Error("idle cleanup evicted a live shared texture")
	}
	runtime.KeepAlive(live)
}
