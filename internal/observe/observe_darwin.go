//go:build darwin

// Package observe subscribes Go functions to NSNotificationCenter and
// NSDistributedNotificationCenter. One Objective-C class with one method
// serves every subscription, so the whole library spends a single purego
// callback slot on notifications.
package observe

import (
	"fmt"
	"sync"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

var (
	classOnce sync.Once
	classErr  error
	class     objc.Class
	selNotify objc.SEL

	mu        sync.Mutex
	observers = map[objc.ID]func(note objc.ID){}
)

func register() error {
	if err := sym.Bind(); err != nil {
		return err
	}
	selNotify = objc.RegisterName("notify:")
	class, classErr = akobjc.RegisterClass(akobjc.ClassDef{
		Name:  uniqueName("GoAppKitObserver"),
		Super: sym.ClsNSObject,
		Methods: []objc.MethodDef{{Cmd: selNotify, Fn: func(self objc.ID, _ objc.SEL, note objc.ID) {
			mu.Lock()
			fn := observers[self]
			mu.Unlock()
			if fn != nil {
				fn(note)
			}
		}}},
	})
	return classErr
}

// uniqueName returns base, or base with a numeric suffix when another copy of
// this library in the process already registered base.
func uniqueName(base string) string {
	name := base
	for i := 2; objc.GetClass(name) != 0; i++ {
		name = fmt.Sprintf("%s%d", base, i)
	}
	return name
}

// UniqueName is uniqueName for the other packages of the library.
func UniqueName(base string) string { return uniqueName(base) }

// Center selects the notification center.
type Center int

const (
	Local       Center = iota // NSNotificationCenter defaultCenter
	Distributed               // NSDistributedNotificationCenter defaultCenter
	// DistributedImmediate is Distributed with delivery while the application
	// is inactive too (NSNotificationSuspensionBehaviorDeliverImmediately):
	// AppKit holds distributed notifications back from an inactive
	// application, which an accessory or background app nearly always is.
	DistributedImmediate
	Workspace // NSWorkspace's notificationCenter (sleep, wake, session)
)

// deliverImmediately is NSNotificationSuspensionBehaviorDeliverImmediately.
const deliverImmediately = 4

// Add subscribes fn to the notification name (a nil object filter). fn runs
// on the thread that posts, which for AppKit's notifications and for
// distributed ones is the main thread. The returned function unsubscribes;
// it is safe to call more than once.
func Add(c Center, name string, fn func(note objc.ID)) (remove func(), err error) {
	classOnce.Do(func() { classErr = register() })
	if classErr != nil {
		return nil, classErr
	}
	var center objc.ID
	switch c {
	case Distributed, DistributedImmediate:
		center = objc.ID(sym.ClsNSDistributedNotificationCenter).Send(sym.SelDefaultCenter)
	case Workspace:
		center = objc.ID(sym.ClsNSWorkspace).Send(sym.SelSharedWorkspace).Send(sym.SelNotificationCenter)
	default:
		center = objc.ID(sym.ClsNSNotificationCenter).Send(sym.SelDefaultCenter)
	}
	var obs objc.ID
	akobjc.WithPool(func() {
		obs = objc.ID(class).Send(sym.SelAlloc).Send(sym.SelInit)
		mu.Lock()
		observers[obs] = fn
		mu.Unlock()
		if c == DistributedImmediate {
			center.Send(sym.SelAddObserverSelectorNameObjectSuspensionBehavior, obs, selNotify, akobjc.NSString(name), objc.ID(0), uint(deliverImmediately))
		} else {
			center.Send(sym.SelAddObserverSelectorNameObject, obs, selNotify, akobjc.NSString(name), objc.ID(0))
		}
	})
	var once sync.Once
	return func() {
		once.Do(func() {
			center.Send(sym.SelRemoveObserver, obs)
			mu.Lock()
			delete(observers, obs)
			mu.Unlock()
			obs.Send(sym.SelRelease)
		})
	}, nil
}
