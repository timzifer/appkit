//go:build darwin

// Package workspace opens URLs and files with their default applications
// and shows files in the Finder, for menu entries such as "Open log folder".
package workspace

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

// ErrNotOpened is returned when NSWorkspace could not open what it was
// given: no application for the scheme, or a missing file.
var ErrNotOpened = errors.New("appkit/workspace: could not open")

func workspace() objc.ID { return objc.ID(sym.ClsNSWorkspace).Send(sym.SelSharedWorkspace) }

// Open opens u with the default application for its scheme.
func Open(u *url.URL) error {
	if err := sym.Bind(); err != nil {
		return err
	}
	var ok bool
	akobjc.WithPool(func() {
		ns := objc.ID(sym.ClsNSURL).Send(sym.SelURLWithString, akobjc.NSString(u.String()))
		ok = ns != 0 && objc.Send[bool](workspace(), sym.SelOpenURL, ns)
	})
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotOpened, u)
	}
	return nil
}

func fileURL(path string) objc.ID {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return objc.ID(sym.ClsNSURL).Send(sym.SelFileURLWithPath, akobjc.NSString(path))
}

// OpenFile opens a file or folder with its default application.
func OpenFile(path string) error {
	if err := sym.Bind(); err != nil {
		return err
	}
	var ok bool
	akobjc.WithPool(func() { ok = objc.Send[bool](workspace(), sym.SelOpenURL, fileURL(path)) })
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotOpened, path)
	}
	return nil
}

// Reveal shows the files in a Finder window, selected.
func Reveal(paths ...string) error {
	if err := sym.Bind(); err != nil {
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	akobjc.WithPool(func() {
		arr := objc.ID(sym.ClsNSMutableArray).Send(sym.SelArray)
		for _, p := range paths {
			arr.Send(sym.SelAddObject, fileURL(p))
		}
		workspace().Send(sym.SelActivateFileViewerSelectingURLs, arr)
	})
	return nil
}
