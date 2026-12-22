//go:build darwin

// Package notify shows user notifications through UNUserNotificationCenter:
// banners and Notification Center entries with actions, text input,
// threads and interruption levels, and the user's responses.
//
//	n, err := notify.New(notify.Options{OnClick: func(id string) { ... }})
//	if err != nil {
//		return err // notify.ErrNoBundle for a bare binary
//	}
//	defer n.Close()
//	if err := n.Authorize(ctx); err != nil { // asks once
//		return err
//	}
//	id, err := n.Send(ctx, notify.Notification{Title: "Backup done", Body: "12 GB in 4 min"})
//
// # Requirements
//
// UNUserNotificationCenter serves only processes inside an application
// bundle with a bundle identifier: New reports ErrNoBundle for a bare
// binary (go run, go build); without that check the notification center
// raises an Objective-C exception and the process dies.
// github.com/timzifer/appkit/cmd/bundle wraps a binary into a minimal .app
// for development and registers it with LaunchServices, which macOS needs
// to know the application; keep it out of /tmp. The user has to allow
// notifications once; Authorize asks.
//
// LevelTimeSensitive needs the entitlement
// com.apple.developer.usernotifications.time-sensitive, which is
// restricted: it needs a provisioning profile (cmd/bundle -sign, -entitlements
// and -profile). Signed ad hoc with the entitlement, the program is killed
// at launch (SIGKILL, measured on macOS 27). Without the entitlement, Send
// still succeeds and macOS delivers the notification as LevelActive.
//
// # One Notifier per process
//
// The notification center has one delegate per process, and the delegate
// receives every response. So there is one open Notifier; New reports
// ErrInUse while another one, or another library, holds the delegate.
//
// Callbacks (OnClick, OnResponse) run on a goroutine of the Notifier, one at
// a time, never on the main thread. Nothing here needs a run loop of the
// caller's or loads AppKit.
package notify

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/timzifer/appkit/internal/eventq"
)

var (
	// ErrUnsupported: the system lacks the UserNotifications classes or
	// messages this package uses.
	ErrUnsupported = errors.New("appkit/notify: not supported on this system")
	// ErrNoBundle is returned by New on macOS when the process does not run
	// from an application bundle with a bundle identifier.
	ErrNoBundle = errors.New("appkit/notify: macOS notifications need an application bundle with a bundle identifier (see github.com/timzifer/appkit/cmd/bundle)")
	// ErrDenied is returned by Authorize when notifications are not allowed:
	// the user or a policy refused, or macOS does not know the application
	// at all. The latter happens for bundles it cannot register, such as one
	// under /tmp; build into ~/Applications or another regular folder.
	ErrDenied = errors.New("appkit/notify: notifications are not allowed for this application")
	// ErrInUse is returned by New while another Notifier is open, or
	// another library (another copy of this one, a host toolkit) has set
	// the notification center's delegate: there is one per process.
	ErrInUse = errors.New("appkit/notify: another Notifier is open")
	// ErrClosed is returned by methods of a closed Notifier.
	ErrClosed = errors.New("appkit/notify: notifier is closed")
)

// Notification is one notification.
type Notification struct {
	// ID identifies the notification. A new notification with the ID of an
	// earlier one replaces it. Empty: Send picks a unique ID.
	ID       string
	Title    string
	Subtitle string
	Body     string
	// Silent suppresses the sound.
	Silent bool
	// Category names a Category registered with Options.Categories or
	// SetCategories; its actions show on the notification. Empty: no
	// actions, a click is all the user can do.
	Category string
	// Thread groups notifications: those with the same Thread are stacked
	// together instead of one by one. Empty: the system's default group.
	Thread string
	// Level says how urgently the notification asks for attention. The
	// zero value is LevelActive.
	Level Level
	// RelevanceScore, from 0 to 1, ranks the notification among the others
	// of this application in the notification summary: the highest is
	// featured. Zero leaves the ranking to the system.
	RelevanceScore float64
}

// Level is the interruption level of a notification: whether it lights up
// the screen, plays its sound and breaks through a Focus.
//
// macOS also knows a critical level, which ignores Focus and the mute
// switch; it needs an entitlement Apple grants on request, so it is not
// offered here.
type Level int

const (
	// LevelActive shows the notification right away, except during a Focus
	// that does not allow this application. The default.
	LevelActive Level = iota
	// LevelPassive adds the notification to the list without a banner,
	// sound or lighting up the screen.
	LevelPassive
	// LevelTimeSensitive is for notifications that need the user now, such
	// as an approval that expires: they break through a Focus and stay on
	// screen longer. The user can switch that off per Focus (System
	// Settings → Focus → the Focus → Apps → Time Sensitive Notifications)
	// and per application (System Settings → Notifications → the
	// application).
	//
	// On macOS the application's signature needs the entitlement
	// com.apple.developer.usernotifications.time-sensitive; without it
	// macOS delivers the notification as LevelActive, and it stays hidden
	// during a Focus. AMFI kills a program at launch whose signature claims
	// the entitlement without a provisioning profile that grants it; see
	// the package documentation.
	LevelTimeSensitive
)

func (l Level) String() string {
	switch l {
	case LevelActive:
		return "active"
	case LevelPassive:
		return "passive"
	case LevelTimeSensitive:
		return "time-sensitive"
	}
	return fmt.Sprintf("Level(%d)", int(l))
}

// Category is a set of actions a notification can offer, chosen with
// Notification.Category.
//
// How actions show is up to the user, not the application: on a banner
// (the default style) they hide behind "Options" until the pointer is on
// the notification, and the banner goes away after a few seconds; on an
// alert (System Settings → Notifications → the application → Alerts) they
// are buttons and the notification stays until the user handles it. Neither
// Authorize nor anything else can choose the style; tell your users if your
// actions need an answer.
type Category struct {
	// ID identifies the category; Notification.Category refers to it.
	ID string
	// Actions in the order they show. macOS shows at most ten.
	Actions []Action
	Options CategoryOptions
	// HiddenPreviewsBodyPlaceholder replaces the body when the user has
	// set "Show previews" to never (or to when unlocked, on a locked
	// screen). Empty: the system's text.
	HiddenPreviewsBodyPlaceholder string
}

// CategoryOptions change how notifications of a Category behave.
type CategoryOptions uint

const (
	// CustomDismissAction reports a dismissal (the user swiped the
	// notification away or clicked its close button) to Options.OnResponse
	// as DismissAction. Without it dismissals are not reported.
	CustomDismissAction CategoryOptions = 1 << iota
	// HiddenPreviewsShowTitle keeps the title visible when previews are
	// hidden.
	HiddenPreviewsShowTitle
	// HiddenPreviewsShowSubtitle keeps the subtitle visible when previews
	// are hidden.
	HiddenPreviewsShowSubtitle
)

// Action is a button of a Category.
type Action struct {
	// ID is reported as Response.Action. It must not be empty, nor
	// DefaultAction or DismissAction.
	ID      string
	Title   string
	Options ActionOptions
	// Icon is the name of an SF Symbol shown next to the title, such as
	// "checkmark" or "xmark". macOS 12 and later; ignored before.
	Icon string
	// Input, when set, makes the action ask for a line of text, reported as
	// Response.Text.
	Input *TextInput
}

// TextInput makes an Action ask for text.
type TextInput struct {
	// ButtonTitle labels the button that sends the text. Empty: "Send".
	ButtonTitle string
	// Placeholder is shown in the empty text field.
	Placeholder string
}

// ActionOptions change how an Action behaves.
type ActionOptions uint

const (
	// Destructive shows the action in red, for "Delete" or "Deny".
	Destructive ActionOptions = 1 << iota
	// AuthenticationRequired lets the action run only on an unlocked
	// device.
	AuthenticationRequired
	// Foreground brings the application to the front.
	Foreground
)

// Response.Action values that are not an Action's ID.
const (
	// DefaultAction is a click on the notification itself.
	DefaultAction = "com.apple.UNNotificationDefaultActionIdentifier"
	// DismissAction is a dismissal, reported only for a Category with
	// CustomDismissAction.
	DismissAction = "com.apple.UNNotificationDismissActionIdentifier"
)

// Response is what the user did with a notification.
type Response struct {
	// ID is the notification's ID.
	ID string
	// Action is DefaultAction, DismissAction or the ID of the Action the
	// user chose.
	Action string
	// Text is what the user typed, for an Action with Input.
	Text string
}

// Options configure a Notifier.
type Options struct {
	// OnClick runs when the user clicks a notification of this process,
	// with that notification's ID. It runs on a goroutine of the Notifier,
	// one call at a time.
	OnClick func(id string)
	// OnResponse runs for every response to a notification of this
	// process: clicks (DefaultAction), actions and, for categories with
	// CustomDismissAction, dismissals. It runs on the same goroutine as
	// OnClick; for a click OnClick runs first when both are set.
	OnResponse func(Response)
	// Categories are registered by New, as by SetCategories.
	Categories []Category
}

// Notifier sends notifications. A process has at most one open Notifier.
type Notifier struct {
	mu     sync.Mutex
	closed bool
	opts   Options
	events *eventq.Queue
	p      *platformNotifier
}

// New opens the Notifier of this process.
func New(opts Options) (*Notifier, error) {
	n := &Notifier{opts: opts, events: eventq.New()}
	p, err := newPlatformNotifier(n)
	if err != nil {
		n.events.Close()
		return nil, err
	}
	n.p = p
	if len(opts.Categories) > 0 {
		if err := n.SetCategories(opts.Categories); err != nil {
			_ = n.Close()
			return nil, err
		}
	}
	return n, nil
}

// SetCategories registers the categories notifications can name, replacing
// all earlier ones.
func (n *Notifier) SetCategories(cats []Category) error {
	if err := n.check(); err != nil {
		return err
	}
	if err := validateCategories(cats); err != nil {
		return err
	}
	return n.p.setCategories(cats)
}

// Delivered returns the IDs of this process's notifications still shown in
// Notification Center, such as after the computer woke up.
func (n *Notifier) Delivered(ctx context.Context) ([]string, error) {
	if err := n.check(); err != nil {
		return nil, err
	}
	return n.p.delivered(ctx)
}

// Authorize asks the user to allow notifications, the first time only: later
// calls report the stored decision without asking. It returns ErrDenied when
// notifications are not allowed.
func (n *Notifier) Authorize(ctx context.Context) error {
	if err := n.check(); err != nil {
		return err
	}
	return n.p.authorize(ctx)
}

// Send shows a notification and returns its ID.
func (n *Notifier) Send(ctx context.Context, note Notification) (string, error) {
	if err := n.check(); err != nil {
		return "", err
	}
	if note.Level < LevelActive || note.Level > LevelTimeSensitive {
		return "", fmt.Errorf("appkit/notify: unknown level %v", note.Level)
	}
	if note.RelevanceScore < 0 || note.RelevanceScore > 1 || note.RelevanceScore != note.RelevanceScore {
		return "", fmt.Errorf("appkit/notify: relevance score %v not in [0, 1]", note.RelevanceScore)
	}
	if note.ID == "" {
		note.ID = newID()
	}
	return note.ID, n.p.send(ctx, note)
}

// Remove withdraws notifications by ID, shown or still pending.
func (n *Notifier) Remove(ids ...string) error {
	if err := n.check(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	n.p.remove(ids)
	return nil
}

// Close releases the notification center's delegate. Notifications already
// shown stay; responses to them are no longer reported. Close is idempotent.
func (n *Notifier) Close() error {
	n.mu.Lock()
	if n.closed {
		n.mu.Unlock()
		return nil
	}
	n.closed = true
	n.mu.Unlock()
	n.p.close()
	n.events.Close()
	return nil
}

func (n *Notifier) check() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed {
		return ErrClosed
	}
	return nil
}

func validateCategories(cats []Category) error {
	seen := make(map[string]bool, len(cats))
	for _, c := range cats {
		if c.ID == "" {
			return errors.New("appkit/notify: category without ID")
		}
		if seen[c.ID] {
			return fmt.Errorf("appkit/notify: category %q twice", c.ID)
		}
		seen[c.ID] = true
		actions := make(map[string]bool, len(c.Actions))
		for _, a := range c.Actions {
			switch {
			case a.ID == "":
				return fmt.Errorf("appkit/notify: category %q: action without ID", c.ID)
			case a.ID == DefaultAction || a.ID == DismissAction:
				return fmt.Errorf("appkit/notify: category %q: action ID %q is reserved", c.ID, a.ID)
			case actions[a.ID]:
				return fmt.Errorf("appkit/notify: category %q: action %q twice", c.ID, a.ID)
			}
			actions[a.ID] = true
		}
	}
	return nil
}

// respond queues OnClick (for DefaultAction) and OnResponse for r.
func (n *Notifier) respond(r Response) {
	click, resp := n.opts.OnClick, n.opts.OnResponse
	if r.Action != DefaultAction {
		click = nil
	}
	if click == nil && resp == nil {
		return
	}
	n.events.Push(func() {
		if click != nil {
			click(r.ID)
		}
		if resp != nil {
			resp(r)
		}
	})
}

// SystemError is an error the notification center reported (an NSError).
type SystemError struct {
	Domain  string // the NSError domain, e.g. UNErrorDomain
	Code    int
	Message string
}

func (e *SystemError) Error() string {
	return fmt.Sprintf("appkit/notify: %s (%s %d)", e.Message, e.Domain, e.Code)
}

// Is makes errors.Is(err, ErrDenied) hold for the service's own "not
// allowed" error.
func (e *SystemError) Is(target error) bool {
	return target == ErrDenied && e.Domain == "UNErrorDomain" && e.Code == unErrorCodeNotificationsNotAllowed
}

// unErrorCodeNotificationsNotAllowed is UNErrorCodeNotificationsNotAllowed.
const unErrorCodeNotificationsNotAllowed = 1
