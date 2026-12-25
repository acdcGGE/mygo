//go:build windows && (amd64 || arm64 || loong64)

package video

import (
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/egoist/mygo/internal/wait"
)

// The structures passed to IPropertyStore have their layouts of 64-bit
// Windows: PROPERTYKEY a GUID and a DWORD, PROPVARIANT 8 bytes of type and
// padding and a 16-byte union, the largest of whose members is BLOB.
func TestPropertyLayout(t *testing.T) {
	if s := unsafe.Sizeof(propertyKey{}); s != 20 {
		t.Errorf("PROPERTYKEY is %d bytes, want 20", s)
	}
	if s, o := unsafe.Sizeof(propVariant{}), unsafe.Offsetof(propVariant{}.val); s != 24 || o != 8 {
		t.Errorf("PROPVARIANT is %d bytes with its value at %d, want 24 and 8", s, o)
	}
}

// Only servers on this computer are reached without the system's proxy.
func TestIsLoopback(t *testing.T) {
	for url, want := range map[string]bool{
		"http://127.0.0.1:58513/video?id=1": true,
		"http://127.8.9.1/a.mp4":            true,
		"http://[::1]:8080/a.mp4":           true,
		"http://LocalHost:80/a.mp4":         true,
		"https://localhost/a.m3u8":          true,
		"http://v11-weba.douyinvod.com/a":   false,
		"http://192.168.1.2/a.mp4":          false,
		"http://localhost.example.com/a":    false,
		"http://[::ffff:8.8.8.8]/a":         false,
		"file:///C:/a.mp4":                  false,
		"not a url\x7f":                     false,
	} {
		if got := isLoopback(url); got != want {
			t.Errorf("isLoopback(%q) = %v, want %v", url, got, want)
		}
	}
}

func TestNotifyReferenceCountOutlivesEngine(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	const comAddRef, comEventNotify = 1, 3
	n, err := newNotify(9001)
	if err != nil {
		t.Fatal(err)
	}
	var queried uintptr
	if hr := call(n, comQueryInterface, uintptr(unsafe.Pointer(&iidIMFMediaEngineNotify)), uintptr(unsafe.Pointer(&queried))); failed(hr) || queried != n {
		t.Fatalf("QueryInterface hr=%#x ptr=%#x, want %#x", uint32(hr), queried, n)
	}
	if got := call(n, comAddRef); got != 3 {
		t.Fatalf("AddRef = %d, want 3", got)
	}
	if got := notifyRelease(n); got != 2 {
		t.Fatalf("engine release = %d, want 2", got)
	}
	if hr := call(n, comEventNotify, eventEnded, 0, 0); hr != 0 {
		t.Fatalf("late EventNotify hr=%#x, want 0", uint32(hr))
	}
	if got := call(n, comRelease); got != 1 {
		t.Fatalf("first async Release = %d, want 1", got)
	}
	if got := call(n, comRelease); got != 0 {
		t.Fatalf("final async Release = %d, want 0", got)
	}
}

// letGoOfVideoDevice waits until only the pool holds the shared device: the
// trim after an earlier test's videos holds it a moment longer.
func letGoOfVideoDevice(t *testing.T) {
	t.Helper()
	wait.Until(t, "the shared device let go of", func() bool {
		videoPool.Lock()
		defer videoPool.Unlock()
		return videoPool.cur == nil || videoPool.cur.refs == 1
	})
}

func TestSharedVideoDeviceReusedAndRetiredOnRemoval(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	letGoOfVideoDevice(t)
	d1, err := acquireVideoDevice()
	if err != nil {
		t.Skip(err)
	}
	firstDev := d1.dev
	d1.put()

	d2, err := acquireVideoDevice()
	if err != nil {
		t.Fatal(err)
	}
	if d2 != d1 || d2.dev != firstDev {
		t.Fatalf("sequential acquire created a new device (%p/%#x vs %p/%#x)", d2, d2.dev, d1, firstDev)
	}

	prev := videoDeviceRemoved
	videoDeviceRemoved = func(uintptr) bool { return true }
	defer func() { videoDeviceRemoved = prev }()

	d3, err := acquireVideoDevice()
	if err != nil {
		d2.put()
		t.Fatal(err)
	}
	videoDeviceRemoved = prev
	if d3 == d2 || d3.dev == firstDev {
		t.Fatal("removed video device was not replaced")
	}
	if d2.dev == 0 {
		t.Fatal("retired video device freed while d2 still held it")
	}
	d2.put()
	if d2.dev != 0 {
		t.Fatal("retired video device was not freed after last holder released it")
	}
	d3.put()
}

// Videos closed one after another have their device trimmed once, soon after,
// and the device stays for the next video.
func TestClosedVideosTrimSharedDevice(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	letGoOfVideoDevice(t)
	d, err := acquireVideoDevice()
	if err != nil {
		t.Skip(err)
	}
	defer d.put()
	trimmed := make(chan uintptr, 8)
	prev := trimVideoDevice
	trimVideoDevice = func(dev uintptr) {
		prev(dev)
		trimmed <- dev
	}
	defer func() { trimVideoDevice = prev }()

	for range 3 {
		e, err := newEngine(source{path: filepath.Join("testdata", "none.mp4")})
		if err != nil {
			t.Fatal(err)
		}
		e.Close()
	}
	select {
	case dev := <-trimmed:
		if dev != d.dev {
			t.Fatalf("trimmed device %#x, want the shared %#x", dev, d.dev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the shared device was not trimmed after its videos closed")
	}
	time.Sleep(trimDelay + 500*time.Millisecond)
	if n := len(trimmed); n != 0 {
		t.Fatalf("%d more trims after one for three videos closed together", n)
	}
	next, err := acquireVideoDevice()
	if err != nil {
		t.Fatal(err)
	}
	defer next.put()
	if next != d {
		t.Fatal("the trimmed device was not kept for the next video")
	}
}

// A seek the engine drops leaves the position the picture's: it held the
// time sought for good, which no eventSeeked came to let go of, and a
// player's bar and danmaku followed that while the picture played on
// (#310). Media Foundation drops a seek without a word where the source has
// no time to seek to (MPEG-TS over HTTP of no known length, GetSeekable
// empty); which streams it finds so varies, so the test drops one itself:
// the seek Seek notes, with no SetCurrentTime for it.
func TestDroppedSeekPositionFollowsPicture(t *testing.T) {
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
	e.Play()
	picture := func(what string) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if _, changed, _ := e.Frame(time.Now()); changed {
				return
			}
		}
		t.Fatalf("no picture %s", what)
	}
	picture("at the start")
	const to = time.Second
	e.mu.Lock()
	e.seekTo, e.seekSince = to, time.Now()
	e.mu.Unlock()
	picture("after the seek")
	if pos := e.Position(); pos > to-200*time.Millisecond {
		t.Errorf("position %v after a seek to %v the engine dropped, want the picture's", pos, to)
	}
}

// Loopback HLS and chunked HTTP streams pass through Media Foundation's
// network source with MFNETSOURCE_PROXYLOCATORFACTORY + MFNETSOURCE_PROXYSETTINGS
// (NONE) + MFNETSOURCE_PROXYRERUNAUTODETECTION + MFNETSOURCE_PROXYBYPASSFORLOCAL,
// invoking directProxyLocator so system proxies never intercept loopback (#258).
func TestDirectResolverStoreAndLoopbackHLS(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	store := directResolverStore()
	if store == 0 {
		t.Fatal("directResolverStore returned 0")
	}
	free(&store)

	// Verify directProxyLocator produces a working direct IMFNetProxyLocator.
	proto, _ := syscall.UTF16PtrFromString("httpd")
	var loc uintptr
	before := DirectProxyCalls()
	if hr := directProxyLocator(directProxy, uintptr(unsafe.Pointer(proto)), uintptr(unsafe.Pointer(&loc))); failed(hr) || loc == 0 {
		t.Fatalf("directProxyLocator failed: hr=%#x loc=%#x", uint32(hr), loc)
	}
	free(&loc)
	if DirectProxyCalls() <= before {
		t.Fatalf("DirectProxyCalls did not increment: before=%d after=%d", before, DirectProxyCalls())
	}

	hlsDir, err := filepath.Abs("testdata/hls")
	if err != nil {
		t.Fatal(err)
	}
	mp4Data, err := os.ReadFile("testdata/rgb.mp4")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/hls/", http.StripPrefix("/hls/", http.FileServer(http.Dir(hlsDir))))
	mux.HandleFunc("/chunked.mp4", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		if r.Method == http.MethodHead {
			return
		}
		w.Write(mp4Data)
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()

	base := "http://" + ln.Addr().String()
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"hls", base + "/hls/rgb.m3u8"},
		{"chunked_mp4", base + "/chunked.mp4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			callsBefore := DirectProxyCalls()
			en, err := newEngine(source{url: tc.url})
			if err != nil {
				t.Fatal(err)
			}
			e := en.(*mfEngine)
			defer e.Close()
			e.SetMuted(true)
			e.Play()
			gotPic := false
			for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(16 * time.Millisecond) {
				if _, changed, _ := e.Frame(time.Now()); changed {
					gotPic = true
					break
				}
				if _, serr := e.State(); serr != nil {
					t.Fatalf("engine failed: %v", serr)
				}
			}
			if !gotPic {
				t.Fatal("no picture from loopback network source")
			}
			if got := DirectProxyCalls() - callsBefore; got == 0 {
				t.Fatalf("DirectProxyCalls did not increase for %s", tc.name)
			}
		})
	}
}
