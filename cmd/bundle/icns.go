package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

// minIconSize is the smallest PNG -icon accepts: 512×512 is the largest
// 1x icon Finder and the system dialogs show.
const minIconSize = 512

// icnsTypes are the ICNS entries written for a PNG icon, each a PNG of the
// given pixel size. The @2x types share sizes with 1x types.
var icnsTypes = []struct {
	typ  string
	size int
}{
	{"icp4", 16},
	{"icp5", 32},
	{"ic07", 128},
	{"ic08", 256},
	{"ic09", 512},
	{"ic10", 1024}, // 512@2x
	{"ic11", 32},   // 16@2x
	{"ic12", 64},   // 32@2x
	{"ic13", 256},  // 128@2x
	{"ic14", 512},  // 256@2x
}

// writeIcon puts the icon at src into Contents/Resources/AppIcon.icns of the
// bundle at out: an .icns file is copied, a square PNG of at least 512×512
// is converted.
func writeIcon(out, src string) error {
	dir := filepath.Join(out, "Contents", "Resources")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(dir, "AppIcon.icns")
	switch strings.ToLower(filepath.Ext(src)) {
	case ".icns":
		data, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(data, []byte("icns")) {
			return fmt.Errorf("icon %s: not an ICNS file", src)
		}
		return os.WriteFile(dst, data, 0o644)
	case ".png":
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		img, err := png.Decode(f)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("icon %s: %w", src, err)
		}
		data, err := icns(img)
		if err != nil {
			return fmt.Errorf("icon %s: %w", src, err)
		}
		return os.WriteFile(dst, data, 0o644)
	default:
		return fmt.Errorf("icon %s: want a .png or .icns file", src)
	}
}

// icns encodes img, which must be square and at least 512×512, as an ICNS
// file of PNG entries. Sizes larger than img are left out.
func icns(img image.Image) ([]byte, error) {
	b := img.Bounds()
	if b.Dx() != b.Dy() {
		return nil, fmt.Errorf("%dx%d is not square", b.Dx(), b.Dy())
	}
	if b.Dx() < minIconSize {
		return nil, fmt.Errorf("%dx%d is smaller than %dx%d", b.Dx(), b.Dy(), minIconSize, minIconSize)
	}
	src := image.NewRGBA64(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(src, src.Bounds(), img, b.Min, draw.Src)

	encoded := map[int][]byte{}
	var body bytes.Buffer
	for _, t := range icnsTypes {
		if t.size > b.Dx() {
			continue
		}
		data, ok := encoded[t.size]
		if !ok {
			var buf bytes.Buffer
			if err := png.Encode(&buf, boxScale(src, t.size)); err != nil {
				return nil, err
			}
			data = buf.Bytes()
			encoded[t.size] = data
		}
		body.WriteString(t.typ)
		_ = binary.Write(&body, binary.BigEndian, uint32(8+len(data)))
		body.Write(data)
	}
	var out bytes.Buffer
	out.WriteString("icns")
	_ = binary.Write(&out, binary.BigEndian, uint32(8+body.Len()))
	out.Write(body.Bytes())
	return out.Bytes(), nil
}

// boxScale downscales the square src to size×size by area averaging: each
// target pixel is the mean of the source area it covers, partial pixels
// weighted by their coverage. It averages premultiplied colour, so fully
// transparent pixels add no colour and edges keep no dark fringe.
func boxScale(src *image.RGBA64, size int) *image.NRGBA {
	n := src.Bounds().Dx()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))
	if n == size {
		draw.Draw(dst, dst.Bounds(), src, image.Point{}, draw.Src)
		return dst
	}
	w := boxWeights(n, size)

	// Horizontal pass into an n-row, size-column buffer of premultiplied
	// channels, then the vertical pass.
	tmp := make([][4]float64, n*size)
	for y := 0; y < n; y++ {
		for x, ws := range w {
			var acc [4]float64
			for _, s := range ws {
				c := src.RGBA64At(s.i, y)
				acc[0] += s.w * float64(c.R)
				acc[1] += s.w * float64(c.G)
				acc[2] += s.w * float64(c.B)
				acc[3] += s.w * float64(c.A)
			}
			tmp[y*size+x] = acc
		}
	}
	for y, ws := range w {
		for x := 0; x < size; x++ {
			var acc [4]float64
			for _, s := range ws {
				c := tmp[s.i*size+x]
				for k := range acc {
					acc[k] += s.w * c[k]
				}
			}
			dst.SetNRGBA(x, y, unpremultiply(acc))
		}
	}
	return dst
}

type boxWeight struct {
	i int
	w float64
}

// boxWeights returns, for each of the size target pixels along an axis of n
// source pixels, the source pixels it covers and their share; the shares of
// one target pixel sum to 1.
func boxWeights(n, size int) [][]boxWeight {
	scale := float64(n) / float64(size)
	out := make([][]boxWeight, size)
	for d := range out {
		lo, hi := float64(d)*scale, float64(d+1)*scale
		for i := int(lo); i < n && float64(i) < hi; i++ {
			cover := min(hi, float64(i+1)) - max(lo, float64(i))
			if cover > 0 {
				out[d] = append(out[d], boxWeight{i, cover / scale})
			}
		}
	}
	return out
}

// unpremultiply turns premultiplied 16-bit channels into a straight 8-bit
// colour.
func unpremultiply(c [4]float64) color.NRGBA {
	a := c[3]
	if a <= 0 {
		return color.NRGBA{}
	}
	to8 := func(v float64) uint8 {
		v = v / a * 255
		return uint8(min(max(v+0.5, 0), 255))
	}
	return color.NRGBA{R: to8(c[0]), G: to8(c[1]), B: to8(c[2]), A: uint8(min(max(a/0xffff*255+0.5, 0), 255))}
}
