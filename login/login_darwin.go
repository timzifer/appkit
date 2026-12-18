//go:build darwin

// Package login registers the application to start at login
// (SMAppService.mainAppService, macOS 13 and later). It needs an application
// bundle; the user can switch it off again in System Settings.
package login

import (
	"errors"
	"fmt"
	"sync"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/bundle"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

//go:generate go run ../cmd/objcgen

const serviceManagementPath = "/System/Library/Frameworks/ServiceManagement.framework/ServiceManagement"

// Errors.
var (
	ErrUnsupported = errors.New("appkit/login: needs macOS 13 or later")
	ErrNoBundle    = errors.New("appkit/login: not running from an application bundle")
)

// Status is SMAppServiceStatus.
type Status int

const (
	NotRegistered    Status = 0
	Enabled          Status = 1
	RequiresApproval Status = 2 // the user has to allow it in System Settings
	NotFound         Status = 3
)

func (s Status) String() string {
	switch s {
	case NotRegistered:
		return "not registered"
	case Enabled:
		return "enabled"
	case RequiresApproval:
		return "requires approval"
	case NotFound:
		return "not found"
	}
	return fmt.Sprintf("Status(%d)", int(s))
}

var (
	bindOnce sync.Once
	bindErr  error
)

func service() (objc.ID, error) {
	bindOnce.Do(func() {
		if err := sym.Bind(); err != nil {
			bindErr = err
			return
		}
		if err := symbols.Resolve("appkit/login", serviceManagementPath); err != nil {
			bindErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
		}
	})
	if bindErr != nil {
		return 0, bindErr
	}
	if !bundle.IsBundled() {
		return 0, ErrNoBundle
	}
	return objc.ID(ClsSMAppService).Send(SelMainAppService), nil
}

// Current reports whether the application starts at login.
func Current() (Status, error) {
	s, err := service()
	if err != nil {
		return NotFound, err
	}
	return Status(objc.Send[int](s, SelStatus)), nil
}

// Register adds the application to the login items.
func Register() error { return call(SelRegisterAndReturnError) }

// Unregister removes it.
func Unregister() error { return call(SelUnregisterAndReturnError) }

func call(sel objc.SEL) error {
	s, err := service()
	if err != nil {
		return err
	}
	var nsErr objc.ID
	var ok bool
	akobjc.WithPool(func() {
		ok = objc.Send[bool](s, sel, &nsErr)
		if !ok && nsErr != 0 {
			err = fmt.Errorf("appkit/login: %s (%s %d)",
				akobjc.GoString(nsErr.Send(sym.SelLocalizedDescription)),
				akobjc.GoString(nsErr.Send(sym.SelDomain)),
				objc.Send[int](nsErr, sym.SelCode))
		}
	})
	if !ok && err == nil {
		err = errors.New("appkit/login: failed")
	}
	return err
}
