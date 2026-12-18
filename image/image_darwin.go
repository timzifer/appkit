//go:build darwin

// Package image turns PNG data or an image.Image into an NSImage: for a
// status item, a menu item or the Dock tile.
package image

import (
	"bytes"
	stdimage "image"
	"image/png"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

// Image is PNG data plus how to show it. The zero Image means none.
type Image struct {
	png      []byte
	template bool
}

// PNG returns an image from PNG data. The slice is not copied.
func PNG(data []byte) Image { return Image{png: data} }

// FromImage encodes img as PNG.
func FromImage(img stdimage.Image) (Image, error) {
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return Image{}, err
	}
	return Image{png: b.Bytes()}, nil
}

// Template marks the image as a template: only its alpha channel counts,
// and AppKit tints it for light, dark and highlighted states. Menu bar icons
// should be templates.
func (i Image) Template() Image {
	i.template = true
	return i
}

// IsTemplate reports whether Template was set.
func (i Image) IsTemplate() bool { return i.template }

// IsZero reports whether the image is empty.
func (i Image) IsZero() bool { return len(i.png) == 0 }

// PNGData returns the PNG data.
func (i Image) PNGData() []byte { return i.png }

// NSImage returns a retained NSImage scaled to height points (keeping the
// aspect ratio; height <= 0 keeps the image's own size), or 0 for the zero
// Image or data AppKit cannot decode. The caller releases it.
func (i Image) NSImage(height float64) objc.ID {
	if i.IsZero() || sym.Bind() != nil {
		return 0
	}
	var img objc.ID
	akobjc.WithPool(func() {
		img = objc.ID(sym.ClsNSImage).Send(sym.SelAlloc).Send(sym.SelInitWithData, akobjc.NSData(i.png))
		if img == 0 {
			return
		}
		if height > 0 {
			sz := objc.Send[sym.Size](img, sym.SelSize)
			w := height
			if sz.Height > 0 {
				w = sz.Width * height / sz.Height
			}
			img.Send(sym.SelSetSize, sym.Size{Width: w, Height: height})
		}
		img.Send(sym.SelSetTemplate, i.template)
	})
	return img
}
