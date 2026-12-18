//go:build darwin

// Package process covers what a background application needs from the
// process as a whole: staying awake (App Nap) and being the only instance.
package process

import (
	"errors"
	"net/url"
	"os"
	"sync"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/bundle"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

// NSActivityUserInitiatedAllowingIdleSystemSleep: no App Nap, no timer
// coalescing, but the Mac may still go to sleep when idle.
const activityOptions = uint64(0x00FFFFFF) &^ (1 << 20)

// PreventAppNap keeps macOS from napping the process until end is called.
// Tray applications without windows are napped otherwise: their timers then
// fire only every few seconds, CEF's message pump included. end is safe to
// call more than once.
func PreventAppNap(reason string) (end func()) {
	if sym.Bind() != nil {
		return func() {}
	}
	var token objc.ID
	akobjc.WithPool(func() {
		info := objc.ID(sym.ClsNSProcessInfo).Send(sym.SelProcessInfo)
		token = akobjc.Retain(info.Send(sym.SelBeginActivityWithOptionsReason, activityOptions, akobjc.NSString(reason)))
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			akobjc.WithPool(func() {
				objc.ID(sym.ClsNSProcessInfo).Send(sym.SelProcessInfo).Send(sym.SelEndActivity, token)
				akobjc.Release(token)
			})
		})
	}
}

// ErrNoBundle: single-instance checks go by bundle identifier.
var ErrNoBundle = errors.New("appkit/process: not running from an application bundle")

// Instance is another running process of this application.
type Instance struct {
	app objc.ID // NSRunningApplication, retained
	pid int
}

// OtherInstance returns another running process with this bundle
// identifier, or nil. A second instance typically hands its URLs over
// (Open), brings the first to the front (Activate) and exits, so that a
// myapp:// link is not swallowed by the instance that was started for it.
func OtherInstance() (*Instance, error) {
	if err := sym.Bind(); err != nil {
		return nil, err
	}
	id := bundle.Identifier()
	if id == "" || !bundle.IsBundled() {
		return nil, ErrNoBundle
	}
	var found *Instance
	akobjc.WithPool(func() {
		apps := objc.ID(sym.ClsNSRunningApplication).Send(sym.SelRunningApplicationsWithBundleIdentifier, akobjc.NSString(id))
		n := objc.Send[uint](apps, sym.SelCount)
		self := os.Getpid()
		for i := uint(0); i < n; i++ {
			a := apps.Send(sym.SelObjectAtIndex, i)
			if pid := objc.Send[int32](a, sym.SelProcessIdentifier); int(pid) != self {
				found = &Instance{app: akobjc.Retain(a), pid: int(pid)}
				return
			}
		}
	})
	return found, nil
}

// PID is the other process's id.
func (i *Instance) PID() int { return i.pid }

// NSApplicationActivateAllWindows.
const activateAllWindows = 1

// Activate brings the other instance to the front.
func (i *Instance) Activate() error {
	var ok bool
	akobjc.WithPool(func() { ok = objc.Send[bool](i.app, sym.SelActivateWithOptions, uint(activateAllWindows)) })
	if !ok {
		return errors.New("appkit/process: could not activate the other instance")
	}
	return nil
}

// Open hands urls to the other instance through LaunchServices; they arrive
// there in app.OnOpen.
func (i *Instance) Open(urls []*url.URL) error {
	if len(urls) == 0 {
		return nil
	}
	akobjc.WithPool(func() {
		arr := objc.ID(sym.ClsNSMutableArray).Send(sym.SelArray)
		for _, u := range urls {
			if ns := objc.ID(sym.ClsNSURL).Send(sym.SelURLWithString, akobjc.NSString(u.String())); ns != 0 {
				arr.Send(sym.SelAddObject, ns)
			}
		}
		cfg := objc.ID(sym.ClsNSWorkspaceOpenConfiguration).Send(sym.SelConfiguration)
		ws := objc.ID(sym.ClsNSWorkspace).Send(sym.SelSharedWorkspace)
		ws.Send(sym.SelOpenURLsWithApplicationAtURLConfigurationCompletionHandler, arr, i.app.Send(sym.SelBundleURL), cfg, objc.ID(0))
	})
	return nil
}

// Release frees the instance.
func (i *Instance) Release() {
	if i != nil {
		akobjc.Release(i.app)
		i.app = 0
	}
}
