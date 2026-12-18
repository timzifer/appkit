//go:build darwin

package image

import (
	stdimage "image"
	"image/color"
	"testing"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

func TestNSImage(t *testing.T) {
	src := stdimage.NewRGBA(stdimage.Rect(0, 0, 32, 16))
	src.Set(1, 1, color.Black)
	img, err := FromImage(src)
	if err != nil {
		t.Fatal(err)
	}
	ns := img.Template().NSImage(8)
	if ns == 0 {
		t.Fatal("NSImage = nil")
	}
	defer akobjc.Release(ns)
	if sz := objc.Send[sym.Size](ns, sym.SelSize); sz.Width != 16 || sz.Height != 8 {
		t.Fatalf("size = %vx%v, want 16x8", sz.Width, sz.Height)
	}
	if (Image{}).NSImage(8) != 0 {
		t.Fatal("zero Image gave an NSImage")
	}
	if PNG([]byte("not a png")).NSImage(8) != 0 {
		t.Fatal("garbage gave an NSImage")
	}
}
