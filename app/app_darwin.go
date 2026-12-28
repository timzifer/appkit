//go:build darwin

// Package app is the NSApplication object and its delegate: the one call to
// sharedApplication in the process (Install), the protocols consumers need
// on it (Require), launch and activation, the main and the Dock menu,
// opened files and URLs, and the Dock tile.
//
// Who drives the run loop is package mainthread's business; everything here
// works in every mode, except what needs the application delegate when a
// host brought its own (ErrForeignDelegate).
package app

import (
	"net/url"
	"sync"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/menu"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/sym"
)

// Policy is the activation policy. The zero value, PolicyUnchanged, leaves
// it to the bundle's Info.plist.
type Policy = nsapp.Policy

// Activation policies.
const (
	PolicyUnchanged  = nsapp.PolicyUnchanged
	PolicyRegular    = nsapp.PolicyRegular    // Dock icon and menu bar
	PolicyAccessory  = nsapp.PolicyAccessory  // no Dock icon; may show windows (tray apps)
	PolicyProhibited = nsapp.PolicyProhibited // no UI at all
)

// Options configure Install.
type Options = nsapp.Options

// Requirement is something NSApp has to provide; see Protocol and Method.
type Requirement = nsapp.Requirement

// MethodDesc describes a protocol method (for protocols the runtime does
// not know yet).
type MethodDesc = akobjc.MethodDesc

// Errors.
var (
	// ErrIncompatibleApp: NSApp exists and lacks a requirement. The error
	// is an *IncompatibleError naming the class and what it lacks.
	ErrIncompatibleApp = nsapp.ErrIncompatibleApp
	// ErrForeignDelegate: the host set its own application delegate, and
	// the feature only works through the delegate.
	ErrForeignDelegate = nsapp.ErrForeignDelegate
)

// IncompatibleError is ErrIncompatibleApp with details.
type IncompatibleError = nsapp.IncompatibleError

// Protocol requires NSApp to adopt the protocol name, such as
// "CefAppProtocol". methods describe it in case the runtime does not know it
// yet. The library's class implements isHandlingSendEvent and
// setHandlingSendEvent: already.
func Protocol(name string, methods ...MethodDesc) Requirement {
	return nsapp.Protocol(name, methods...)
}

// Method requires NSApp to answer sel, implemented by fn
// (func(self objc.ID, cmd objc.SEL, ...)) on the library's class. types is
// the Objective-C type encoding, needed if NSApp exists already.
func Method(sel, types string, fn any) Requirement { return nsapp.Method(sel, types, fn) }

// Require registers requirements before Install, which builds NSApp's class
// from them. After Install they are checked (and added to the library's own
// class where possible); what NSApp cannot meet gives ErrIncompatibleApp.
func Require(rs ...Requirement) error { return nsapp.Require(rs...) }

// Install creates NSApp unless it exists, and sets the library's delegate
// unless the host has one. It is the only place in the process that should
// call sharedApplication. Idempotent, and fine in helper processes: with
// PolicyUnchanged it leaves the activation policy alone.
//
// On the main thread it runs inline; from any other goroutine it needs a
// running main loop.
func Install(opts Options) (objc.ID, error) { return nsapp.Install(opts) }

// Current returns NSApp without creating it: 0 until Install (or a host)
// called sharedApplication. Libraries that send messages to NSApp, such as
// currentEvent from a click handler, use it instead of sharedApplication,
// which would fix NSApp's class before Install could choose it.
func Current() objc.ID { return nsapp.Current() }

// OnSendEvent adds a hook that runs on the main thread, synchronously,
// before NSApp dispatches each event. Keep it short. Only works when NSApp
// is the library's class.
func OnSendEvent(hook func(ev objc.ID)) error {
	if _, err := Install(Options{}); err != nil {
		return err
	}
	return nsapp.OnSendEvent(hook)
}

func installed() (objc.ID, error) { return Install(Options{}) }

var finishOnce sync.Once

// FinishLaunching completes AppKit's launch sequence for loops that never
// call [NSApp run] (mainthread.ExternalPump): without it there is no key
// window and no menu bar. Idempotent, and a no-op once NSApp runs.
func FinishLaunching() error {
	a, err := installed()
	if err != nil {
		return err
	}
	dispatch.Do(func() {
		if objc.Send[bool](a, sym.SelIsRunning) {
			return
		}
		finishOnce.Do(func() { a.Send(sym.SelFinishLaunching) })
	})
	return nil
}

// Activate brings the application to the front. A binary started outside
// a bundle runs with the prohibited policy; it is promoted to regular
// first, since it could not show a key window otherwise. A bundle that
// declares itself an agent (LSUIElement) keeps its policy.
func Activate() error {
	a, err := installed()
	if err != nil {
		return err
	}
	dispatch.Do(func() {
		if objc.Send[int](a, sym.SelActivationPolicy) == PolicyProhibited.NS() {
			a.Send(sym.SelSetActivationPolicy, PolicyRegular.NS())
		}
		a.Send(sym.SelActivateIgnoringOtherApps, true)
	})
	return nil
}

// SetActivationPolicy sets the activation policy.
func SetActivationPolicy(p Policy) error {
	a, err := installed()
	if err != nil {
		return err
	}
	if p == PolicyUnchanged {
		return nil
	}
	dispatch.Do(func() { a.Send(sym.SelSetActivationPolicy, p.NS()) })
	return nil
}

// ActivationPolicy returns the current activation policy.
func ActivationPolicy() (Policy, error) {
	a, err := installed()
	if err != nil {
		return PolicyUnchanged, err
	}
	var v int
	dispatch.Do(func() { v = objc.Send[int](a, sym.SelActivationPolicy) })
	return nsapp.FromNS(v), nil
}

// ShowInDock switches between PolicyRegular (Dock icon) and
// PolicyAccessory at run time. Typical for tray apps: a Dock icon only while
// a window is open.
func ShowInDock(show bool) error {
	if show {
		return SetActivationPolicy(PolicyRegular)
	}
	return SetActivationPolicy(PolicyAccessory)
}

var (
	menuMu   sync.Mutex
	mainMenu *menu.Menu
	dockMenu *menu.Menu
)

// SetMainMenu replaces the menu bar. Each top-level item is one menu of the
// bar and needs a Submenu; the first is the application menu, whose label
// macOS replaces with the application's name. Keyboard shortcuts such as
// Cmd-C and Cmd-Q are dispatched through the main menu, so a windowed app
// needs one.
func SetMainMenu(items ...menu.Item) error {
	a, err := installed()
	if err != nil {
		return err
	}
	m, err := menu.New(items, menu.Options{})
	if err != nil {
		return err
	}
	dispatch.Do(func() { a.Send(sym.SelSetMainMenu, m.ID()) })
	menuMu.Lock()
	old := mainMenu
	mainMenu = m
	menuMu.Unlock()
	old.Release()
	return nil
}

// DefaultMenu returns a minimal main menu for name: an application menu
// with Hide and Quit, and an Edit menu whose entries (Undo, Redo, Cut, Copy,
// Paste, Select All) go through the responder chain to the focused view.
func DefaultMenu(name string) []menu.Item {
	if name == "" {
		name = "Application"
	}
	return []menu.Item{
		{Label: name, Submenu: []menu.Item{
			{Label: "Hide " + name, Action: "hide:", Key: "h"},
			{Label: "Hide Others", Action: "hideOtherApplications:", Key: "h", Modifiers: menu.Command | menu.Option},
			{Label: "Show All", Action: "unhideAllApplications:"},
			menu.Separator(),
			{Label: "Quit " + name, Action: "terminate:", Key: "q"},
		}},
		{Label: "Edit", Submenu: []menu.Item{
			{Label: "Undo", Action: "undo:", Key: "z"},
			{Label: "Redo", Action: "redo:", Key: "z", Modifiers: menu.Command | menu.Shift},
			menu.Separator(),
			{Label: "Cut", Action: "cut:", Key: "x"},
			{Label: "Copy", Action: "copy:", Key: "c"},
			{Label: "Paste", Action: "paste:", Key: "v"},
			{Label: "Select All", Action: "selectAll:", Key: "a"},
		}},
		{Label: "Window", Submenu: []menu.Item{
			{Label: "Minimize", Action: "performMiniaturize:", Key: "m"},
			{Label: "Close", Action: "performClose:", Key: "w"},
		}},
	}
}

// InstallDefaultMenu sets DefaultMenu(name) as the main menu unless there
// already is one, so a host with its own menu bar keeps it.
func InstallDefaultMenu(name string) error {
	a, err := installed()
	if err != nil {
		return err
	}
	var has bool
	dispatch.Do(func() { has = a.Send(sym.SelMainMenu) != 0 })
	if has {
		return nil
	}
	return SetMainMenu(DefaultMenu(name)...)
}

// SetDockMenu sets the menu shown above the standard entries when the Dock
// icon is right-clicked. No items removes it. Needs the library's delegate.
func SetDockMenu(items ...menu.Item) error {
	if _, err := installed(); err != nil {
		return err
	}
	if !nsapp.OwnDelegate() {
		return ErrForeignDelegate
	}
	var m *menu.Menu
	var id objc.ID
	if len(items) > 0 {
		var err error
		if m, err = menu.New(items, menu.Options{}); err != nil {
			return err
		}
		id = m.ID()
	}
	if err := nsapp.SetDockMenu(id); err != nil {
		m.Release()
		return err
	}
	menuMu.Lock()
	old := dockMenu
	dockMenu = m
	menuMu.Unlock()
	old.Release()
	return nil
}

// OnOpen sets the handler for files and URLs the application is asked to
// open: documents of its CFBundleDocumentTypes, URLs of its CFBundleURLTypes
// schemes (OAuth callbacks), files dropped on the Dock icon. What arrived
// before the handler was set, such as the document of a cold start by double
// click, is delivered right away. The handler runs on the library's event
// goroutine, never on the main thread.
func OnOpen(h func(urls []*url.URL)) error {
	if _, err := installed(); err != nil {
		return err
	}
	return nsapp.OnOpen(h)
}

// OnQuit sets the question asked before the application quits: Cmd-Q, Quit in
// the Dock menu, logout, shutdown. If h returns false, the application stays,
// and a logout is cancelled. If it returns true, the quit goes on as without a
// handler: Run's context ends. A context that ends for another reason does not
// ask. nil removes the handler.
//
// h runs on a goroutine of the library's, never on the main thread, and may take
// its time, for example to show a sheet with mainthread.Async. While it has not
// answered, further requests to quit are ignored (AppKit itself would end the
// process), if NSApp is of the library's class. mainthread.Do works in h,
// unless the quit came from inside a function given to Do or Async.
//
// It returns ErrForeignDelegate when the host owns the delegate.
func OnQuit(h func() bool) error {
	if _, err := installed(); err != nil {
		return err
	}
	return nsapp.OnQuit(h)
}

// OnReopen sets the handler for a click on the Dock icon of the running
// application. hasVisibleWindows is always false when the host owns the
// delegate.
func OnReopen(h func(hasVisibleWindows bool)) error {
	if _, err := installed(); err != nil {
		return err
	}
	return nsapp.OnReopen(h)
}
