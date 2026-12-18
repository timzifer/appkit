//go:build darwin

// Package appearance reports light or dark mode and the accent color, and
// tells when either changes: for icons that differ between light and dark,
// or a web view's prefers-color-scheme.
package appearance

import (
	"image/color"
	"time"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/observe"
	"github.com/timzifer/appkit/internal/sym"
)

// Dark reports whether the application appears dark. With NSApp it asks
// NSApp's effective appearance (which honors an app-wide override); before
// NSApp exists it reads the system setting.
func Dark() bool {
	if sym.Bind() != nil {
		return false
	}
	var dark bool
	akobjc.WithPool(func() {
		if a := nsapp.Current(); a != 0 {
			dispatch.Do(func() {
				names := objc.ID(sym.ClsNSMutableArray).Send(sym.SelArray)
				names.Send(sym.SelAddObject, akobjc.NSString("NSAppearanceNameAqua"))
				names.Send(sym.SelAddObject, akobjc.NSString("NSAppearanceNameDarkAqua"))
				best := a.Send(sym.SelEffectiveAppearance).Send(sym.SelBestMatchFromAppearancesWithNames, names)
				dark = akobjc.GoString(best) == "NSAppearanceNameDarkAqua"
			})
			return
		}
		defaults := objc.ID(sym.ClsNSUserDefaults).Send(sym.SelStandardUserDefaults)
		dark = akobjc.GoString(defaults.Send(sym.SelStringForKey, akobjc.NSString("AppleInterfaceStyle"))) == "Dark"
	})
	return dark
}

// Accent returns the system accent color (controlAccentColor) in sRGB.
func Accent() color.NRGBA {
	if sym.Bind() != nil {
		return color.NRGBA{}
	}
	var c color.NRGBA
	akobjc.WithPool(func() {
		srgb := objc.ID(sym.ClsNSColorSpace).Send(sym.SelSRGBColorSpace)
		col := objc.ID(sym.ClsNSColor).Send(sym.SelControlAccentColor).Send(sym.SelColorUsingColorSpace, srgb)
		if col == 0 {
			return
		}
		to8 := func(sel objc.SEL) uint8 {
			v := objc.Send[float64](col, sel)
			return uint8(min(max(v, 0), 1)*255 + 0.5)
		}
		c = color.NRGBA{R: to8(sym.SelRedComponent), G: to8(sym.SelGreenComponent), B: to8(sym.SelBlueComponent), A: to8(sym.SelAlphaComponent)}
	})
	return c
}

// settle is how long after the notification NSApp's effective appearance is
// read again: the distributed notification can arrive before AppKit has
// updated it.
const settle = 100 * time.Millisecond

// OnChange calls fn when light/dark mode or the accent color change. fn runs
// on the library's event goroutine. The notifications are delivered through
// the main run loop, so someone has to drive it.
func OnChange(fn func()) (remove func(), err error) {
	q := nsapp.Queue()
	notify := func(objc.ID) { dispatch.After(settle, func() { q.Push(fn) }) }
	var removers []func()
	for _, n := range []struct {
		c    observe.Center
		name string
	}{
		{observe.Distributed, "AppleInterfaceThemeChangedNotification"},
		{observe.Distributed, "AppleColorPreferencesChangedNotification"},
		{observe.Local, "NSSystemColorsDidChangeNotification"},
	} {
		r, err := observe.Add(n.c, n.name, notify)
		if err != nil {
			for _, r := range removers {
				r()
			}
			return nil, err
		}
		removers = append(removers, r)
	}
	return func() {
		for _, r := range removers {
			r()
		}
	}, nil
}
