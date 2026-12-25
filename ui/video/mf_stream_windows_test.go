//go:build windows && (amd64 || arm64 || loong64)

package video

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"
	"unsafe"
)

// serveLoopback serves h on this computer and returns its URL.
func serveLoopback(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String() + "/stream.mp4"
}

// A video of this computer's server seeks whatever Media Foundation's
// network source would say of it: on Windows 11 26300 that source said
// no for every one, and the bar did nothing (#310). It plays on through a
// server that lets go of each answer short of its end, as an upstream
// relayed may.
func TestLoopbackVideoSeeks(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	data, err := os.ReadFile("testdata/rgb.mp4")
	if err != nil {
		t.Fatal(err)
	}
	for _, short := range []bool{false, true} {
		t.Run(map[bool]string{false: "whole", true: "short"}[short], func(t *testing.T) {
			url := serveLoopback(t, func(w http.ResponseWriter, r *http.Request) {
				if short {
					w = shortWriter{w, 1000}
				}
				http.ServeContent(w, r, "stream.mp4", time.Time{}, bytes.NewReader(data))
			})
			seeks(t, url)
		})
	}
}

// shortWriter sends n bytes of a body at most: the server closes the
// connection short of the length it told.
type shortWriter struct {
	http.ResponseWriter
	n int
}

func (w shortWriter) Write(b []byte) (int, error) {
	if len(b) > w.n {
		w.ResponseWriter.Write(b[:w.n])
		return w.n, io.ErrShortWrite
	}
	return w.ResponseWriter.Write(b)
}

// seeks plays the video at url, seeks it to 1 s and checks it lands.
func seeks(t *testing.T, url string) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	en, err := newEngine(source{url: url})
	if err != nil {
		t.Fatal(err)
	}
	e := en.(*mfEngine)
	defer e.Close()
	e.Play()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, changed, _ := e.Frame(time.Now()); changed {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no picture")
		}
	}
	const canSeek = 0x2 // MFMEDIASOURCE_CAN_SEEK
	var flags uint32
	call(e.ex, engineExSourceFlags, uintptr(unsafe.Pointer(&flags)))
	if flags&canSeek == 0 {
		t.Fatalf("source flags %#x, want MFMEDIASOURCE_CAN_SEEK", flags)
	}
	e.Pause()
	const to = time.Second
	e.Seek(to)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		e.Frame(time.Now())
		e.mu.Lock()
		pending := !e.seekSince.IsZero()
		e.mu.Unlock()
		if !pending {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the seek never landed")
		}
	}
	if at := callGetDouble(e.engine, engineGetCurrentTime); at < 0.9 {
		t.Errorf("at %.3fs after a seek to %v", at, to)
	}
}

// Closing a player whose server stopped sending lets go of the request
// the engine waits on, which held a thread of Media Foundation's and the
// connection for as long as the server sent nothing.
func TestLoopbackVideoClosesWhileStalled(t *testing.T) {
	if err := loadMediaFoundation(); err != nil {
		t.Skip(err)
	}
	data, err := os.ReadFile("testdata/rgb.mp4")
	if err != nil {
		t.Fatal(err)
	}
	stalled := make(chan struct{})
	defer close(stalled)
	reading := make(chan struct{}, 8)
	left := make(chan struct{}, 8)
	url := serveLoopback(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-"+strconv.Itoa(len(data)-1)+"/"+strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(data[:64])
		w.(http.Flusher).Flush()
		reading <- struct{}{}
		select {
		case <-stalled:
		case <-r.Context().Done():
			left <- struct{}{}
		}
	})
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	en, err := newEngine(source{url: url})
	if err != nil {
		t.Fatal(err)
	}
	en.Play()
	<-reading
	time.Sleep(300 * time.Millisecond) // the engine waits on the read
	en.Close()
	select {
	case <-left:
	case <-time.After(3 * time.Second):
		t.Fatal("the stalled request still open 3 s after Close")
	}
}
