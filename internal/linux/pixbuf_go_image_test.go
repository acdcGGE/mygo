//go:build linux && !android && (amd64 || arm64 || loong64)

package linux

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
	"unsafe"
)

// The Go decode path keeps the picture's straight alpha: a see-through red
// pixel must stay 255,0,0,128 in the pixbuf, not the 128,0,0,128 that
// premultiplying would leave, and it must not need GdkPixbuf's loader (which
// would go through glycin and a temp file).
func TestPixbufFromGoImageKeepsStraightAlpha(t *testing.T) {
	if err := load(); err != nil {
		t.Skipf("GTK libraries unavailable: %v", err)
	}
	img := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 128})
	img.SetNRGBA(1, 0, color.NRGBA{R: 0, G: 0, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	pix, err := pixbufFromGoImage(buf.Bytes())
	if err != nil {
		t.Fatalf("pixbufFromGoImage: %v", err)
	}
	defer gObjectUnref(pix)

	stride := int(gdkPixbufGetRowstride(pix))
	pixels := gdkPixbufGetPixels(pix)
	base := *(*unsafe.Pointer)(unsafe.Pointer(&pixels))
	row := unsafe.Slice((*byte)(base), stride)
	got := row[:8]
	want := []byte{255, 0, 0, 128, 0, 0, 255, 255}
	if !bytes.Equal(got, want) {
		t.Fatalf("pixels %v, want %v", got, want)
	}
}

// A format Go cannot read still goes to the loader, so the fallback keeps
// working for pictures only GdkPixbuf knows.
func TestPixbufFromGoImageRejectsUnknownFormat(t *testing.T) {
	if _, err := pixbufFromGoImage([]byte("BM not a picture Go decodes")); err == nil {
		t.Fatal("bytes Go cannot decode were accepted")
	}
}
