package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func solidImage(n int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

type icnsEntry struct {
	typ  string
	data []byte
}

// parseICNS checks the container structure and returns its entries.
func parseICNS(t *testing.T, data []byte) []icnsEntry {
	t.Helper()
	if len(data) < 8 || string(data[:4]) != "icns" {
		t.Fatalf("no icns magic: % x", data[:min(len(data), 8)])
	}
	if total := binary.BigEndian.Uint32(data[4:8]); int(total) != len(data) {
		t.Fatalf("total length %d, file has %d bytes", total, len(data))
	}
	var out []icnsEntry
	for rest := data[8:]; len(rest) > 0; {
		if len(rest) < 8 {
			t.Fatalf("truncated entry header: %d bytes left", len(rest))
		}
		n := int(binary.BigEndian.Uint32(rest[4:8]))
		if n < 8 || n > len(rest) {
			t.Fatalf("entry %q: length %d, %d bytes left", rest[:4], n, len(rest))
		}
		out = append(out, icnsEntry{string(rest[:4]), rest[8:n]})
		rest = rest[n:]
	}
	return out
}

func TestICNSStructure(t *testing.T) {
	want := map[string]int{}
	for _, e := range icnsTypes {
		want[e.typ] = e.size
	}
	for _, c := range []struct {
		src     int
		missing []string
	}{
		{1024, nil},
		{600, []string{"ic10"}},
		{512, []string{"ic10"}},
	} {
		data, err := icns(solidImage(c.src, color.NRGBA{R: 200, G: 40, B: 90, A: 255}))
		if err != nil {
			t.Fatalf("%d: %v", c.src, err)
		}
		var got []string
		for _, e := range parseICNS(t, data) {
			got = append(got, e.typ)
			img, err := png.Decode(bytes.NewReader(e.data))
			if err != nil {
				t.Fatalf("%d: %s: payload is not a PNG: %v", c.src, e.typ, err)
			}
			if b := img.Bounds(); b.Dx() != want[e.typ] || b.Dy() != want[e.typ] {
				t.Errorf("%d: %s is %v, want %dx%d", c.src, e.typ, b, want[e.typ], want[e.typ])
			}
			if want[e.typ] > c.src {
				t.Errorf("%d: %s (%d px) is larger than the source", c.src, e.typ, want[e.typ])
			}
		}
		for typ := range want {
			if slices.Contains(c.missing, typ) == slices.Contains(got, typ) {
				t.Errorf("%d: entries %v, want all but %v", c.src, got, c.missing)
				break
			}
		}
	}
}

func TestICNSRejectsBadSource(t *testing.T) {
	for name, img := range map[string]image.Image{
		"not square": image.NewNRGBA(image.Rect(0, 0, 1024, 512)),
		"too small":  image.NewNRGBA(image.Rect(0, 0, 256, 256)),
	} {
		if _, err := icns(img); err == nil {
			t.Errorf("%s: icns succeeded", name)
		}
	}
}

func TestBoxScaleKeepsSolidColour(t *testing.T) {
	c := color.NRGBA{R: 10, G: 120, B: 230, A: 255}
	src := image.NewRGBA64(image.Rect(0, 0, 600, 600))
	srcImg := solidImage(600, c)
	for y := 0; y < 600; y++ {
		for x := 0; x < 600; x++ {
			src.Set(x, y, srcImg.At(x, y))
		}
	}
	for _, size := range []int{16, 32, 128, 512, 600} {
		out := boxScale(src, size)
		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				if got := out.NRGBAAt(x, y); got != c {
					t.Fatalf("%d: pixel %d,%d = %v, want %v", size, x, y, got, c)
				}
			}
		}
	}
}

// Left half opaque white, right half transparent black, the border falling
// inside target pixels: the colour must stay white where alpha is not zero,
// and alpha must average.
func TestBoxScaleNoDarkFringe(t *testing.T) {
	const n = 30
	src := image.NewRGBA64(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n/2; x++ {
			src.Set(x, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
		}
	}
	out := boxScale(src, 4) // 7.5 source pixels per target pixel
	for y := 0; y < 4; y++ {
		for x, wantA := range []uint8{255, 255, 0, 0} {
			got := out.NRGBAAt(x, y)
			if got.A != wantA {
				t.Errorf("pixel %d,%d alpha %d, want %d", x, y, got.A, wantA)
			}
		}
	}
	out = boxScale(src, 3) // 10 per pixel: the middle one is half covered
	mid := out.NRGBAAt(1, 1)
	if mid.A < 126 || mid.A > 129 {
		t.Errorf("middle alpha %d, want about 128", mid.A)
	}
	if mid.R != 255 || mid.G != 255 || mid.B != 255 {
		t.Errorf("middle colour %v darkened by the transparent half", mid)
	}

	// Uniform half-transparent colour keeps both colour and alpha.
	c := color.NRGBA{R: 40, G: 160, B: 220, A: 128}
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			src.Set(x, y, c)
		}
	}
	for _, size := range []int{4, 7} {
		got := boxScale(src, size).NRGBAAt(size/2, size/2)
		if got != c {
			t.Errorf("%d: half-transparent colour %v, want %v", size, got, c)
		}
	}
}

func writePNG(t *testing.T, path string, img image.Image) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunIcon(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "demo")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	build := func(name, icon string) (plist []byte, err error) {
		app := filepath.Join(dir, name+".app")
		if err := run(options{id: "dev.example.demo", out: app, version: "1", exes: []string{exe}, icon: icon}); err != nil {
			return nil, err
		}
		return os.ReadFile(filepath.Join(app, "Contents", "Info.plist"))
	}
	iconPath := func(name string) string {
		return filepath.Join(dir, name+".app", "Contents", "Resources", "AppIcon.icns")
	}

	plain, err := build("Demo", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "CFBundleIconFile") {
		t.Errorf("Info.plist without -icon has CFBundleIconFile:\n%s", plain)
	}
	if _, err := os.Stat(filepath.Join(dir, "Demo.app", "Contents", "Resources")); !os.IsNotExist(err) {
		t.Errorf("Resources exists without -icon: %v", err)
	}

	// The icon adds exactly one key; everything else stays as it was.
	const iconKey = "\t<key>CFBundleIconFile</key>\n\t<string>AppIcon</string>\n"
	png512 := filepath.Join(dir, "icon.png")
	writePNG(t, png512, solidImage(512, color.NRGBA{R: 1, G: 2, B: 3, A: 255}))
	withIcon, err := build("Demo", png512)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Replace(string(withIcon), iconKey, "", 1); got != string(plain) || got == string(withIcon) {
		t.Errorf("Info.plist with -icon:\n%s\nwant the plain one plus %q", withIcon, iconKey)
	}
	data, err := os.ReadFile(iconPath("Demo"))
	if err != nil {
		t.Fatal(err)
	}
	parseICNS(t, data)

	// An .icns file is copied as is.
	icnsFile := filepath.Join(dir, "given.icns")
	if err := os.WriteFile(icnsFile, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := build("Copied", icnsFile); err != nil {
		t.Fatal(err)
	}
	if copied, err := os.ReadFile(iconPath("Copied")); err != nil || !bytes.Equal(copied, data) {
		t.Errorf("copied .icns differs (%v)", err)
	}

	small := filepath.Join(dir, "small.png")
	writePNG(t, small, solidImage(256, color.NRGBA{A: 255}))
	wide := filepath.Join(dir, "wide.png")
	writePNG(t, wide, image.NewNRGBA(image.Rect(0, 0, 1024, 512)))
	fake := filepath.Join(dir, "fake.icns")
	if err := os.WriteFile(fake, []byte("not an icon"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{small, wide, fake, exe} {
		if _, err := build("Bad", bad); err == nil {
			t.Errorf("-icon %s succeeded", filepath.Base(bad))
		}
	}
}
