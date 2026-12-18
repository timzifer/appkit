//go:build darwin

// Package bundle reports whether the process runs from an application
// bundle and where the bundle keeps its things. Several macOS services
// (notifications, login items, URL schemes) only work for bundles.
package bundle

import (
	"strings"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

func mainBundleString(sel *objc.SEL) string { // a pointer: the selector is only set once Bind ran
	if sym.Bind() != nil {
		return ""
	}
	var s string
	akobjc.WithPool(func() {
		s = akobjc.GoString(objc.ID(sym.ClsNSBundle).Send(sym.SelMainBundle).Send(*sel))
	})
	return s
}

// IsBundled reports whether the process runs from an .app bundle with a
// bundle identifier.
func IsBundled() bool { return strings.HasSuffix(Path(), ".app") && Identifier() != "" }

// Identifier is CFBundleIdentifier, "" outside a bundle.
func Identifier() string { return mainBundleString(&sym.SelBundleIdentifier) }

// Path is the bundle directory (for a bare binary, the directory it is in).
func Path() string { return mainBundleString(&sym.SelBundlePath) }

// ResourcePath is Contents/Resources of the bundle.
func ResourcePath() string { return mainBundleString(&sym.SelResourcePath) }

// FrameworksPath is Contents/Frameworks of the bundle.
func FrameworksPath() string { return mainBundleString(&sym.SelPrivateFrameworksPath) }

// ExecutablePath is the path of the main executable.
func ExecutablePath() string { return mainBundleString(&sym.SelExecutablePath) }

// Info returns a string value of the bundle's Info.plist, "" if it is
// missing or not a string.
func Info(key string) string {
	if sym.Bind() != nil {
		return ""
	}
	var s string
	akobjc.WithPool(func() {
		v := objc.ID(sym.ClsNSBundle).Send(sym.SelMainBundle).Send(sym.SelObjectForInfoDictionaryKey, akobjc.NSString(key))
		if v != 0 && objc.Send[bool](v, sym.SelIsKindOfClass, sym.ClsNSString) {
			s = akobjc.GoString(v)
		}
	})
	return s
}
