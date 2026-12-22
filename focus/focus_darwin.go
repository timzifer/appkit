//go:build darwin

// Package focus tells whether a Focus (Do Not Disturb, Work, Sleep, ...) is
// on, through INFocusStatusCenter (macOS 12 and later).
//
// An application that asks the user something time-bound, such as an
// approval that expires, can use it to ask another way while a Focus holds
// its notifications back, or to tell why nobody answered:
//
//	if _, err := focus.Authorize(ctx); err != nil { // asks once
//		return err
//	}
//	switch s, err := focus.Current(); {
//	case err != nil: // ErrNoEntitlement, for one: see Requirements
//	case s == focus.On: // a notification would probably go unseen
//	}
//
// # Requirements
//
// The process must run from an application bundle (see
// github.com/timzifer/appkit/cmd/bundle) whose Info.plist has
// NSFocusStatusUsageDescription, the sentence the permission dialog shows;
// cmd/bundle -plist NSFocusStatusUsageDescription="..." adds it. Without it
// macOS would end the process on the first request, so the functions here
// report ErrNoUsageDescription instead.
//
// Reading the status also needs the entitlement
// com.apple.developer.usernotifications.communication (Xcode's
// Communication Notifications capability), which is restricted: it needs a
// provisioning profile (cmd/bundle -sign, -entitlements and -profile).
// Measured on macOS 27:
//
//   - Without the entitlement, Authorize asks and reports Authorized, but
//     donotdisturbd refuses the status ("App is missing Communication
//     Notifications entitlement") and isFocused reads NO, as if no Focus
//     were on. Current checks the process's signature first and reports
//     ErrNoEntitlement instead of a wrong Off.
//   - Signed ad hoc with the entitlement, macOS refuses to launch the
//     program (launchd spawn error 163).
//
// The user has to allow access once (System Settings → Privacy & Security →
// Focus); Authorize asks. Until then, and after a refusal, Current reports
// Unknown.
package focus

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/bundle"
	akobjc "github.com/timzifer/appkit/objc"

	in "github.com/timzifer/appkit/internal/intents"
)

// UsageDescriptionKey is the Info.plist key with the sentence the
// permission dialog shows.
const UsageDescriptionKey = "NSFocusStatusUsageDescription"

var (
	// ErrUnsupported: the system lacks INFocusStatusCenter (before macOS 12).
	ErrUnsupported = errors.New("appkit/focus: not supported on this system")
	// ErrNoBundle: the process does not run from an application bundle with
	// a bundle identifier.
	ErrNoBundle = errors.New("appkit/focus: the Focus status needs an application bundle with a bundle identifier (see github.com/timzifer/appkit/cmd/bundle)")
	// ErrNoUsageDescription: the bundle's Info.plist lacks
	// NSFocusStatusUsageDescription; macOS would end the process when asked.
	ErrNoUsageDescription = errors.New("appkit/focus: Info.plist lacks " + UsageDescriptionKey + " (cmd/bundle -plist " + UsageDescriptionKey + "=...)")
	// ErrNoEntitlement is returned by Current when the process's signature
	// lacks Entitlement: macOS would report every Focus as off.
	ErrNoEntitlement = errors.New("appkit/focus: the signature lacks the entitlement " + Entitlement + ", without which macOS reports no Focus")
)

// Authorization is INFocusStatusAuthorizationStatus: whether the user lets
// the application read the Focus status.
type Authorization int

const (
	// NotDetermined: the user was not asked yet (Authorize asks).
	NotDetermined Authorization = 0
	// Restricted: a policy forbids access; the user cannot change it.
	Restricted Authorization = 1
	// Denied: the user refused.
	Denied Authorization = 2
	// Authorized: the user allowed access.
	Authorized Authorization = 3
)

func (a Authorization) String() string {
	switch a {
	case NotDetermined:
		return "not determined"
	case Restricted:
		return "restricted"
	case Denied:
		return "denied"
	case Authorized:
		return "authorized"
	}
	return fmt.Sprintf("Authorization(%d)", int(a))
}

// Status is whether a Focus is on.
type Status int

const (
	// Unknown: the application may not read the Focus status (not
	// authorized), or the system does not know.
	Unknown Status = iota
	// Off: no Focus is on.
	Off
	// On: a Focus is on.
	On
)

func (s Status) String() string {
	switch s {
	case Unknown:
		return "unknown"
	case Off:
		return "off"
	case On:
		return "on"
	}
	return fmt.Sprintf("Status(%d)", int(s))
}

var (
	centerOnce sync.Once
	centerErr  error
	center     objc.ID // the process-wide INFocusStatusCenter, not owned
)

// defaultCenter binds Intents and returns the process's center.
func defaultCenter() (objc.ID, error) {
	centerOnce.Do(func() {
		if err := in.Bind(); err != nil {
			centerErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
			return
		}
		akobjc.WithPool(func() {
			center = objc.ID(in.ClsINFocusStatusCenter).Send(in.SelDefaultCenter)
		})
		if center == 0 {
			centerErr = ErrUnsupported
		}
	})
	return center, centerErr
}

// check reports what keeps this process from asking.
func check() error {
	if bundle.Identifier() == "" {
		return ErrNoBundle
	}
	if bundle.Info(UsageDescriptionKey) == "" {
		return ErrNoUsageDescription
	}
	return nil
}

// AuthorizationStatus reports the user's decision without asking.
//
// In a new process it may report NotDetermined although the user decided
// long ago: measured on macOS 27, it did so until Authorize had run, which
// then reported the stored decision without a dialog. Call Authorize at
// start-up instead; it asks once only.
func AuthorizationStatus() (Authorization, error) {
	if err := check(); err != nil {
		return NotDetermined, err
	}
	c, err := defaultCenter()
	if err != nil {
		return NotDetermined, err
	}
	var a Authorization
	akobjc.WithPool(func() { a = Authorization(objc.Send[int](c, in.SelAuthorizationStatus)) })
	return a, nil
}

// Authorize asks the user to let the application read the Focus status, the
// first time only: later calls report the stored decision without asking.
func Authorize(ctx context.Context) (Authorization, error) {
	if err := check(); err != nil {
		return NotDetermined, err
	}
	c, err := defaultCenter()
	if err != nil {
		return NotDetermined, err
	}
	done := make(chan Authorization, 1)
	block := objc.NewBlock(func(_ objc.Block, status int) {
		done <- Authorization(status)
	})
	akobjc.WithPool(func() { c.Send(in.SelRequestAuthorizationWithCompletionHandler, block) })
	block.Release() // the center keeps its own copy until it called it
	select {
	case a := <-done:
		return a, nil
	case <-ctx.Done():
		return NotDetermined, ctx.Err()
	}
}

// Current reports whether a Focus is on. It is cheap enough to call before
// every notification (a few milliseconds). Without authorization it reports
// Unknown, without Entitlement ErrNoEntitlement.
func Current() (Status, error) {
	if err := check(); err != nil {
		return Unknown, err
	}
	if !entitled() {
		return Unknown, ErrNoEntitlement
	}
	c, err := defaultCenter()
	if err != nil {
		return Unknown, err
	}
	s := Unknown
	akobjc.WithPool(func() {
		focused := c.Send(in.SelFocusStatus).Send(in.SelIsFocused) // NSNumber, nil when unknown
		switch {
		case focused == 0:
		case objc.Send[bool](focused, in.SelBoolValue):
			s = On
		default:
			s = Off
		}
	})
	return s, nil
}
