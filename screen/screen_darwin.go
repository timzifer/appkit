//go:build darwin

// Package screen lists the displays and converts AppKit's coordinates
// (origin bottom left of the primary screen, y up) into the ones most other
// code expects (origin top left of the primary screen, y down). All values
// are in points.
package screen

import (
	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/observe"
	"github.com/timzifer/appkit/internal/sym"
)

// Point is a position, origin top left of the primary screen.
type Point struct{ X, Y float64 }

// Rect is a rectangle, origin top left of the primary screen.
type Rect struct{ X, Y, Width, Height float64 }

// Screen is one display.
type Screen struct {
	ID   uint32 // CGDirectDisplayID
	Name string
	// Frame is the whole display, VisibleFrame without menu bar and Dock.
	Frame, VisibleFrame Rect
	// Scale is backingScaleFactor: 2 on Retina displays.
	Scale float64
	// Primary is the screen with the menu bar, the origin of the
	// coordinates.
	Primary bool
}

// All returns the screens, the primary one first. It runs on the main
// thread (inline when called there).
func All() []Screen {
	if sym.Bind() != nil {
		return nil
	}
	var out []Screen
	dispatch.Do(func() {
		screens := objc.ID(sym.ClsNSScreen).Send(sym.SelScreens)
		n := objc.Send[uint](screens, sym.SelCount)
		var h float64
		for i := uint(0); i < n; i++ {
			s := screens.Send(sym.SelObjectAtIndex, i)
			f := objc.Send[sym.Rect](s, sym.SelFrame)
			if i == 0 {
				h = f.Size.Height
			}
			v := objc.Send[sym.Rect](s, sym.SelVisibleFrame)
			num := s.Send(sym.SelDeviceDescription).Send(sym.SelObjectForKey, akobjc.NSString("NSScreenNumber"))
			out = append(out, Screen{
				ID:           objc.Send[uint32](num, sym.SelUnsignedIntValue),
				Name:         akobjc.GoString(s.Send(sym.SelLocalizedName)),
				Frame:        flip(f, h),
				VisibleFrame: flip(v, h),
				Scale:        objc.Send[float64](s, sym.SelBackingScaleFactor),
				Primary:      i == 0,
			})
		}
	})
	return out
}

// Primary returns the screen with the menu bar.
func Primary() (Screen, bool) {
	all := All()
	if len(all) == 0 {
		return Screen{}, false
	}
	return all[0], true
}

// PrimaryHeight is the height of the primary screen, the reference for
// flipping coordinates; 0 without screens.
func PrimaryHeight() float64 {
	if sym.Bind() != nil {
		return 0
	}
	var h float64
	dispatch.Do(func() {
		first := objc.ID(sym.ClsNSScreen).Send(sym.SelScreens).Send(sym.SelFirstObject)
		if first != 0 {
			h = objc.Send[sym.Rect](first, sym.SelFrame).Size.Height
		}
	})
	return h
}

func flip(r sym.Rect, h float64) Rect {
	return Rect{X: r.Origin.X, Y: h - (r.Origin.Y + r.Size.Height), Width: r.Size.Width, Height: r.Size.Height}
}

// FromAppKit converts a rectangle in AppKit's screen coordinates, such as
// -[NSWindow frame].
func FromAppKit(x, y, width, height float64) Rect {
	return flip(sym.Rect{Origin: sym.Point{X: x, Y: y}, Size: sym.Size{Width: width, Height: height}}, PrimaryHeight())
}

// PointFromAppKit converts a point in AppKit's screen coordinates.
func PointFromAppKit(x, y float64) Point {
	return Point{X: x, Y: PrimaryHeight() - y}
}

// MouseLocation is where the mouse pointer is now.
func MouseLocation() Point {
	if sym.Bind() != nil {
		return Point{}
	}
	var p sym.Point
	dispatch.Do(func() { p = objc.Send[sym.Point](objc.ID(sym.ClsNSEvent), sym.SelMouseLocation) })
	return PointFromAppKit(p.X, p.Y)
}

// OnChange calls fn when displays are added, removed, rearranged or change
// resolution (NSApplicationDidChangeScreenParametersNotification). fn runs
// on the library's event goroutine. The notification needs NSApp, which
// OnChange installs if nobody did yet.
func OnChange(fn func()) (remove func(), err error) {
	if _, err := nsapp.Install(nsapp.Options{}); err != nil {
		return nil, err
	}
	q := nsapp.Queue()
	return observe.Add(observe.Local, "NSApplicationDidChangeScreenParametersNotification", func(objc.ID) { q.Push(fn) })
}
