//go:build darwin

package notify

// The notification center: the delegate, and the messages behind the
// Notifier's methods.

import (
	"context"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/bundle"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/observe"
	u "github.com/timzifer/appkit/internal/unotify"
)

// UserNotifications constants.
const (
	unAuthorizationOptionBadge = 1 << 0
	unAuthorizationOptionSound = 1 << 1
	unAuthorizationOptionAlert = 1 << 2

	unPresentationOptionSound  = 1 << 1
	unPresentationOptionList   = 1 << 3
	unPresentationOptionBanner = 1 << 4

	unActionOptionAuthenticationRequired = 1 << 0
	unActionOptionDestructive            = 1 << 1
	unActionOptionForeground             = 1 << 2

	unCategoryOptionCustomDismissAction        = 1 << 0
	unCategoryOptionHiddenPreviewsShowTitle    = 1 << 2
	unCategoryOptionHiddenPreviewsShowSubtitle = 1 << 3
)

// unInterruptionLevel maps a Level to UNNotificationInterruptionLevel
// (passive 0, active 1, timeSensitive 2, critical 3).
func unInterruptionLevel(l Level) uint {
	switch l {
	case LevelPassive:
		return 0
	case LevelTimeSensitive:
		return 2
	}
	return 1
}

// Action icons arrived with macOS 12. They are not in symbols.txt, whose
// every line must exist for Bind to pass; actionIcons looks them up once.
var (
	iconOnce          sync.Once
	clsActionIcon     objc.Class
	selIconWithName   objc.SEL // +[UNNotificationActionIcon iconWithSystemImageName:]
	selActionWithIcon objc.SEL // +[UNNotificationAction actionWithIdentifier:title:options:icon:]
	selTextWithIcon   objc.SEL // +[UNTextInputNotificationAction actionWithIdentifier:title:options:icon:textInputButtonTitle:textInputPlaceholder:]
)

// actionIcons reports whether this system has action icons.
func actionIcons() bool {
	iconOnce.Do(func() {
		c := objc.GetClass("UNNotificationActionIcon")
		selIconWithName = objc.RegisterName("iconWithSystemImageName:")
		selActionWithIcon = objc.RegisterName("actionWithIdentifier:title:options:icon:")
		selTextWithIcon = objc.RegisterName("actionWithIdentifier:title:options:icon:textInputButtonTitle:textInputPlaceholder:")
		responds := func(c objc.Class, sel objc.SEL) bool {
			return objc.Send[bool](objc.ID(c), u.SelRespondsToSelector, sel)
		}
		if c != 0 && responds(c, selIconWithName) &&
			responds(u.ClsUNNotificationAction, selActionWithIcon) &&
			responds(u.ClsUNTextInputNotificationAction, selTextWithIcon) {
			clsActionIcon = c
		}
	})
	return clsActionIcon != 0
}

var (
	delegateOnce  sync.Once
	delegateErr   error
	delegateClass objc.Class

	// active is the open Notifier's platform side; the delegate reports to it.
	activeMu sync.Mutex
	active   *platformNotifier
)

type platformNotifier struct {
	n        *Notifier
	center   objc.ID // not owned: the process-wide notification center
	delegate objc.ID // retained; the center holds its delegate weakly
}

func registerDelegate() error {
	var err error
	delegateClass, err = akobjc.RegisterClass(akobjc.ClassDef{
		Name:      observe.UniqueName("GoAppKitNotifyDelegate"),
		Super:     u.ClsNSObject,
		Protocols: []string{"UNUserNotificationCenterDelegate"},
		Methods: []objc.MethodDef{
			{
				// Show banners while the application is frontmost too; a tray
				// application often is, and would otherwise see nothing.
				Cmd: objc.RegisterName("userNotificationCenter:willPresentNotification:withCompletionHandler:"),
				Fn: func(_ objc.ID, _ objc.SEL, _, _ objc.ID, handler unsafe.Pointer) {
					akobjc.CallBlock(handler, unPresentationOptionBanner|unPresentationOptionList|unPresentationOptionSound)
				},
			},
			{
				Cmd: objc.RegisterName("userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:"),
				Fn: func(_ objc.ID, _ objc.SEL, _, response objc.ID, handler unsafe.Pointer) {
					defer akobjc.CallBlock(handler)
					r := Response{
						ID:     akobjc.GoString(response.Send(u.SelNotification).Send(u.SelRequest).Send(u.SelIdentifier)),
						Action: akobjc.GoString(response.Send(u.SelActionIdentifier)),
					}
					if objc.Send[bool](response, u.SelIsKindOfClass, objc.ID(u.ClsUNTextInputNotificationResponse)) {
						r.Text = akobjc.GoString(response.Send(u.SelUserText))
					}
					activeMu.Lock()
					p := active
					activeMu.Unlock()
					if p != nil {
						p.n.respond(r)
					}
				},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("appkit/notify: %w", err)
	}
	return nil
}

func newPlatformNotifier(n *Notifier) (*platformNotifier, error) {
	if err := u.Bind(); err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrUnsupported, err)
	}
	if bundle.Identifier() == "" {
		// Without a bundle identifier currentNotificationCenter raises an
		// Objective-C exception and the process dies; stop here instead.
		return nil, ErrNoBundle
	}
	delegateOnce.Do(func() { delegateErr = registerDelegate() })
	if delegateErr != nil {
		return nil, delegateErr
	}

	activeMu.Lock()
	defer activeMu.Unlock()
	if active != nil {
		return nil, ErrInUse
	}
	p := &platformNotifier{n: n}
	inUse := false
	akobjc.WithPool(func() {
		p.center = objc.ID(u.ClsUNUserNotificationCenter).Send(u.SelCurrentNotificationCenter)
		// Another copy of this package, or a host toolkit, may own the
		// delegate; taking it over would steal its responses.
		if p.center.Send(u.SelDelegate) != 0 {
			inUse = true
			return
		}
		p.delegate = objc.ID(delegateClass).Send(u.SelAlloc).Send(u.SelInit)
		p.center.Send(u.SelSetDelegate, p.delegate)
	})
	if inUse {
		return nil, ErrInUse
	}
	active = p
	return p, nil
}

func (p *platformNotifier) authorize(ctx context.Context) error {
	type result struct {
		granted bool
		err     error
	}
	done := make(chan result, 1)
	block := objc.NewBlock(func(_ objc.Block, granted bool, nsErr objc.ID) {
		done <- result{granted, nsError(nsErr)}
	})
	akobjc.WithPool(func() {
		p.center.Send(u.SelRequestAuthorizationWithOptionsCompletionHandler,
			uint(unAuthorizationOptionAlert|unAuthorizationOptionSound|unAuthorizationOptionBadge), block)
	})
	block.Release() // the center keeps its own copy until it called it
	select {
	case r := <-done:
		if r.err != nil {
			return r.err // a *SystemError; "not allowed" matches ErrDenied
		}
		if !r.granted {
			return ErrDenied
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *platformNotifier) send(ctx context.Context, note Notification) error {
	done := make(chan error, 1)
	block := objc.NewBlock(func(_ objc.Block, nsErr objc.ID) {
		done <- nsError(nsErr)
	})
	akobjc.WithPool(func() {
		content := objc.ID(u.ClsUNMutableNotificationContent).Send(u.SelAlloc).Send(u.SelInit)
		content.Send(u.SelSetTitle, akobjc.NSString(note.Title))
		if note.Subtitle != "" {
			content.Send(u.SelSetSubtitle, akobjc.NSString(note.Subtitle))
		}
		content.Send(u.SelSetBody, akobjc.NSString(note.Body))
		if note.Category != "" {
			content.Send(u.SelSetCategoryIdentifier, akobjc.NSString(note.Category))
		}
		if note.Thread != "" {
			content.Send(u.SelSetThreadIdentifier, akobjc.NSString(note.Thread))
		}
		if !note.Silent {
			content.Send(u.SelSetSound, objc.ID(u.ClsUNNotificationSound).Send(u.SelDefaultSound))
		}
		content.Send(u.SelSetInterruptionLevel, unInterruptionLevel(note.Level))
		if note.RelevanceScore != 0 {
			content.Send(u.SelSetRelevanceScore, note.RelevanceScore)
		}
		req := objc.ID(u.ClsUNNotificationRequest).Send(u.SelRequestWithIdentifierContentTrigger,
			akobjc.NSString(note.ID), content, objc.ID(0))
		content.Send(u.SelRelease)
		p.center.Send(u.SelAddNotificationRequestWithCompletionHandler, req, block)
	})
	block.Release()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *platformNotifier) setCategories(cats []Category) error {
	akobjc.WithPool(func() {
		objs := make([]objc.ID, len(cats))
		for i, c := range cats {
			objs[i] = category(c)
		}
		p.center.Send(u.SelSetNotificationCategories, objc.ID(u.ClsNSSet).Send(u.SelSetWithArray, nsArray(objs)))
	})
	return nil
}

// category builds an autoreleased UNNotificationCategory.
func category(c Category) objc.ID {
	actions := make([]objc.ID, len(c.Actions))
	for i, a := range c.Actions {
		actions[i] = action(a)
	}
	var opts uint
	if c.Options&CustomDismissAction != 0 {
		opts |= unCategoryOptionCustomDismissAction
	}
	if c.Options&HiddenPreviewsShowTitle != 0 {
		opts |= unCategoryOptionHiddenPreviewsShowTitle
	}
	if c.Options&HiddenPreviewsShowSubtitle != 0 {
		opts |= unCategoryOptionHiddenPreviewsShowSubtitle
	}
	id, acts, intents := akobjc.NSString(c.ID), nsArray(actions), nsArray(nil)
	if c.HiddenPreviewsBodyPlaceholder != "" {
		return objc.ID(u.ClsUNNotificationCategory).Send(u.SelCategoryWithIdentifierActionsIntentIdentifiersHiddenPreviewsBodyPlaceholderOptions,
			id, acts, intents, akobjc.NSString(c.HiddenPreviewsBodyPlaceholder), opts)
	}
	return objc.ID(u.ClsUNNotificationCategory).Send(u.SelCategoryWithIdentifierActionsIntentIdentifiersOptions, id, acts, intents, opts)
}

// action builds an autoreleased UNNotificationAction or
// UNTextInputNotificationAction.
func action(a Action) objc.ID {
	var opts uint
	if a.Options&AuthenticationRequired != 0 {
		opts |= unActionOptionAuthenticationRequired
	}
	if a.Options&Destructive != 0 {
		opts |= unActionOptionDestructive
	}
	if a.Options&Foreground != 0 {
		opts |= unActionOptionForeground
	}
	id, title := akobjc.NSString(a.ID), akobjc.NSString(a.Title)
	var icon objc.ID
	if a.Icon != "" && actionIcons() {
		icon = objc.ID(clsActionIcon).Send(selIconWithName, akobjc.NSString(a.Icon))
	}
	if in := a.Input; in != nil {
		button := in.ButtonTitle
		if button == "" {
			button = "Send"
		}
		b, ph := akobjc.NSString(button), akobjc.NSString(in.Placeholder)
		if icon != 0 {
			return objc.ID(u.ClsUNTextInputNotificationAction).Send(selTextWithIcon, id, title, opts, icon, b, ph)
		}
		return objc.ID(u.ClsUNTextInputNotificationAction).Send(u.SelActionWithIdentifierTitleOptionsTextInputButtonTitleTextInputPlaceholder, id, title, opts, b, ph)
	}
	if icon != 0 {
		return objc.ID(u.ClsUNNotificationAction).Send(selActionWithIcon, id, title, opts, icon)
	}
	return objc.ID(u.ClsUNNotificationAction).Send(u.SelActionWithIdentifierTitleOptions, id, title, opts)
}

func (p *platformNotifier) delivered(ctx context.Context) ([]string, error) {
	done := make(chan []string, 1)
	block := objc.NewBlock(func(_ objc.Block, notes objc.ID) {
		n := objc.Send[uint](notes, u.SelCount)
		ids := make([]string, 0, n)
		for i := range n {
			note := notes.Send(u.SelObjectAtIndex, i)
			ids = append(ids, akobjc.GoString(note.Send(u.SelRequest).Send(u.SelIdentifier)))
		}
		done <- ids
	})
	akobjc.WithPool(func() {
		p.center.Send(u.SelGetDeliveredNotificationsWithCompletionHandler, block)
	})
	block.Release()
	select {
	case ids := <-done:
		return ids, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// nsArray returns an autoreleased NSArray of objs.
func nsArray(objs []objc.ID) objc.ID {
	if len(objs) == 0 {
		return objc.ID(u.ClsNSArray).Send(u.SelArrayWithObjectsCount, unsafe.Pointer(nil), uint(0))
	}
	return objc.ID(u.ClsNSArray).Send(u.SelArrayWithObjectsCount, unsafe.Pointer(&objs[0]), uint(len(objs)))
}

func (p *platformNotifier) remove(ids []string) {
	akobjc.WithPool(func() {
		objs := make([]objc.ID, len(ids))
		for i, id := range ids {
			objs[i] = akobjc.NSString(id)
		}
		arr := nsArray(objs)
		p.center.Send(u.SelRemoveDeliveredNotificationsWithIdentifiers, arr)
		p.center.Send(u.SelRemovePendingNotificationRequestsWithIdentifiers, arr)
	})
}

func (p *platformNotifier) close() {
	activeMu.Lock()
	defer activeMu.Unlock()
	akobjc.WithPool(func() {
		p.center.Send(u.SelSetDelegate, objc.ID(0))
		p.delegate.Send(u.SelRelease)
	})
	p.delegate = 0
	if active == p {
		active = nil
	}
}

// nsError turns an NSError into a *SystemError; nil stays nil.
func nsError(e objc.ID) error {
	if e == 0 {
		return nil
	}
	return &SystemError{
		Domain:  akobjc.GoString(e.Send(u.SelDomain)),
		Code:    objc.Send[int](e, u.SelCode),
		Message: akobjc.GoString(e.Send(u.SelLocalizedDescription)),
	}
}
