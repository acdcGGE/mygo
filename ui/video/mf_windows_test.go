//go:build windows && (amd64 || arm64 || loong64)

package video

import (
	"testing"
	"unsafe"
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
