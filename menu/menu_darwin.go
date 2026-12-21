//go:build darwin

// Package menu builds an NSMenu from a tree of values: for a status item
// (systray), the Dock menu and the main menu (package app), or a context
// menu.
//
// A Menu is built from a tree of Items and changed with Update, also while
// it is on screen: an update that keeps the structure shows at once, one
// that changes it is applied when the menu has closed. Click callbacks never
// run on the main thread: they go through a queue (Options.Dispatch), so a
// slow handler cannot block AppKit.
package menu

import (
	"bytes"
	"sync"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/image"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/observe"
	"github.com/timzifer/appkit/internal/sym"
)

// Modifier is a key-equivalent modifier (NSEventModifierFlags).
type Modifier uint

// Modifiers.
const (
	Shift   Modifier = 1 << 17
	Control Modifier = 1 << 18
	Option  Modifier = 1 << 19
	Command Modifier = 1 << 20
)

// Item is one entry of a menu.
type Item struct {
	Label   string
	Tooltip string
	Icon    image.Image
	// Disabled greys the item out.
	Disabled bool
	// Checked shows a check mark next to the label.
	Checked bool
	// Submenu turns the item into a submenu; OnClick and Action are
	// ignored then.
	Submenu []Item
	// OnClick runs on the menu's dispatcher when the item is chosen.
	OnClick func()
	// Action, instead of OnClick, sends an Objective-C action message
	// through the responder chain (nil target): "copy:", "paste:",
	// "terminate:", "hide:". This is how standard menu entries reach
	// whatever view has the focus.
	Action string
	// Key is the key equivalent, such as "q" or "c". Modifiers default to
	// Command when Key is set.
	Key       string
	Modifiers Modifier

	separator bool
}

// Separator returns a separator line.
func Separator() Item { return Item{separator: true} }

// IsSeparator reports whether the item is a separator line.
func (it Item) IsSeparator() bool { return it.separator }

// IconHeight is the height in points of menu item icons.
const IconHeight = 16.0

// Options configure a Menu.
type Options struct {
	// Title of the menu; shown for submenus of the main menu.
	Title string
	// Dispatch runs click and open callbacks. The default is the library's
	// event queue, a goroutine of its own.
	Dispatch func(func())
	// OnWillOpen runs (through Dispatch) each time the menu is about to
	// open.
	OnWillOpen func()
	// OnDidClose runs (through Dispatch) each time the menu has closed,
	// after the handler of the item chosen to close it, if any, has been
	// handed to Dispatch.
	OnDidClose func()
}

// Menu is a built NSMenu and the Go handlers its items call.
type Menu struct {
	ns       objc.ID // retained NSMenu
	target   objc.ID // retained target and delegate
	handlers map[int]func()
	opts     Options
	nextTag  int

	// Main thread only.
	items      []Item // what the NSMenu shows
	open       bool
	pending    []Item // structural update waiting for the menu to close
	hasPending bool
	released   bool // Release was called while the menu was open
}

var (
	classOnce sync.Once
	classErr  error
	class     objc.Class
	selItem   objc.SEL
	selOpen   objc.SEL
	selClose  objc.SEL

	// menus maps a target to its Menu. Main thread only.
	menus = map[objc.ID]*Menu{}
)

func register() error {
	if err := sym.Bind(); err != nil {
		return err
	}
	selItem = objc.RegisterName("itemClicked:")
	selOpen = objc.RegisterName("menuWillOpen:")
	selClose = objc.RegisterName("menuDidClose:")
	class, classErr = akobjc.RegisterClass(akobjc.ClassDef{
		Name:      observe.UniqueName("GoAppKitMenuTarget"),
		Super:     sym.ClsNSObject,
		Protocols: []string{"NSMenuDelegate"},
		Methods: []objc.MethodDef{
			{Cmd: selItem, Fn: func(self objc.ID, _ objc.SEL, sender objc.ID) {
				if m := menus[self]; m != nil {
					m.emit(m.handlers[objc.Send[int](sender, sym.SelTag)])
				}
			}},
			{Cmd: selOpen, Fn: func(self objc.ID, _ objc.SEL, _ objc.ID) {
				if m := menus[self]; m != nil {
					m.open = true
					m.emit(m.opts.OnWillOpen)
				}
			}},
			{Cmd: selClose, Fn: func(self objc.ID, _ objc.SEL, _ objc.ID) {
				if m := menus[self]; m != nil {
					m.open = false
					// AppKit may send the chosen item's action after
					// menuDidClose:. Wait for the current event to finish,
					// so that click still finds its handler.
					dispatch.Async(m.didClose)
				}
			}},
		},
	})
	return classErr
}

// didClose applies what waited for the menu to close. Main thread.
func (m *Menu) didClose() {
	if m.ns == 0 {
		return
	}
	if !m.open {
		if m.released {
			m.emit(m.opts.OnDidClose)
			m.teardown()
			return
		}
		if m.hasPending {
			items := m.pending
			m.pending, m.hasPending = nil, false
			m.apply(items)
		}
	}
	m.emit(m.opts.OnDidClose)
}

// New builds a menu on the main thread (inline when called there, otherwise
// through the main queue, so the main loop has to run).
func New(items []Item, opts Options) (*Menu, error) {
	classOnce.Do(func() { classErr = register() })
	if classErr != nil {
		return nil, classErr
	}
	if opts.Dispatch == nil {
		q := nsapp.Queue()
		opts.Dispatch = q.Push
	}
	m := &Menu{handlers: map[int]func(){}, opts: opts}
	dispatch.Do(func() {
		m.target = objc.ID(class).Send(sym.SelAlloc).Send(sym.SelInit)
		menus[m.target] = m
		m.ns = m.build(items, opts.Title)
		m.items = items
		m.ns.Send(sym.SelSetDelegate, m.target)
	})
	return m, nil
}

// ID returns the NSMenu. It stays valid until Release.
func (m *Menu) ID() objc.ID { return m.ns }

// IsOpen reports whether the menu is on screen.
func (m *Menu) IsOpen() bool {
	if m == nil {
		return false
	}
	var open bool
	dispatch.Do(func() { open = m.ns != 0 && m.open })
	return open
}

// Update changes the items of the menu in place; the NSMenu (ID) stays the
// same.
//
// When the new items have the same structure as the current ones (the same
// number of items, separators in the same places, submenus of the same
// shape, the same Action, Key and Modifiers), Update changes label, tooltip,
// icon, Checked and Disabled of the existing entries and swaps their
// OnClick handlers. An open menu shows the change at once, and its clicks
// run the new handlers.
//
// Otherwise the entries are rebuilt: at once while the menu is closed, and
// after it has closed while it is open (the open menu keeps working with
// the current handlers until then; a later Update replaces a pending one).
//
// Update on a released menu does nothing. The items must not be changed
// after the call.
func (m *Menu) Update(items []Item) {
	if m == nil {
		return
	}
	dispatch.Do(func() {
		if m.ns == 0 || m.released {
			return
		}
		if sameShape(m.items, items) {
			m.pending, m.hasPending = nil, false
			m.refresh(m.ns, m.items, items)
			m.items = items
			return
		}
		if m.open {
			m.pending, m.hasPending = items, true
			return
		}
		m.apply(items)
	})
}

// Release frees the menu. Safe to call more than once and on nil. A menu
// that is open is freed when it has closed, so the click that closes it
// still runs its handler.
func (m *Menu) Release() {
	if m == nil {
		return
	}
	dispatch.Do(func() {
		if m.open && m.ns != 0 {
			m.released = true
			m.pending, m.hasPending = nil, false
			return
		}
		m.teardown()
	})
}

// teardown frees the NSMenu and the target. Main thread.
func (m *Menu) teardown() {
	if m.ns != 0 {
		m.ns.Send(sym.SelSetDelegate, objc.ID(0))
		m.ns.Send(sym.SelRelease)
		m.ns = 0
	}
	if m.target != 0 {
		delete(menus, m.target)
		m.target.Send(sym.SelRelease)
		m.target = 0
	}
	m.handlers = nil
	m.items, m.pending, m.hasPending = nil, nil, false
}

func (m *Menu) emit(fn func()) {
	if fn != nil {
		m.opts.Dispatch(fn)
	}
}

// apply replaces the entries of the NSMenu with items. Main thread.
func (m *Menu) apply(items []Item) {
	m.ns.Send(sym.SelRemoveAllItems)
	m.handlers = map[int]func(){}
	m.fill(m.ns, items)
	m.items = items
}

// sameShape reports whether b can be shown by changing the entries built
// for a in place.
func sameShape(a, b []Item) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.separator != y.separator {
			return false
		}
		if x.separator {
			continue
		}
		if (len(x.Submenu) > 0) != (len(y.Submenu) > 0) || x.Action != y.Action ||
			x.Key != y.Key || x.Modifiers != y.Modifiers {
			return false
		}
		if len(x.Submenu) > 0 && !sameShape(x.Submenu, y.Submenu) {
			return false
		}
	}
	return true
}

// refresh changes the entries of menu, built for old, to show items, which
// have the same shape. Main thread.
func (m *Menu) refresh(menu objc.ID, old, items []Item) {
	for i, it := range items {
		if it.separator {
			continue
		}
		was := old[i]
		mi := menu.Send(sym.SelItemAtIndex, i)
		if it.Label != was.Label {
			mi.Send(sym.SelSetTitle, akobjc.NSString(it.Label))
		}
		if it.Tooltip != was.Tooltip {
			var tip objc.ID
			if it.Tooltip != "" {
				tip = akobjc.NSString(it.Tooltip)
			}
			mi.Send(sym.SelSetToolTip, tip)
		}
		if !sameIcon(it.Icon, was.Icon) {
			img := it.Icon.NSImage(IconHeight)
			mi.Send(sym.SelSetImage, img)
			if img != 0 {
				img.Send(sym.SelRelease)
			}
		}
		if it.Disabled != was.Disabled {
			mi.Send(sym.SelSetEnabled, !it.Disabled)
		}
		if it.Checked != was.Checked {
			mi.Send(sym.SelSetState, state(it.Checked))
		}
		if len(it.Submenu) > 0 {
			sub := mi.Send(sym.SelSubmenu)
			if it.Label != was.Label {
				sub.Send(sym.SelSetTitle, akobjc.NSString(it.Label))
			}
			m.refresh(sub, was.Submenu, it.Submenu)
			continue
		}
		if it.Action == "" {
			m.handlers[objc.Send[int](mi, sym.SelTag)] = it.OnClick
		}
	}
}

func sameIcon(a, b image.Image) bool {
	return a.IsTemplate() == b.IsTemplate() && bytes.Equal(a.PNGData(), b.PNGData())
}

func state(checked bool) int {
	if checked {
		return 1
	}
	return 0
}

// build returns a retained NSMenu for items. Main thread.
func (m *Menu) build(items []Item, title string) objc.ID {
	menu := objc.ID(sym.ClsNSMenu).Send(sym.SelAlloc).Send(sym.SelInitWithTitle, akobjc.NSString(title))
	menu.Send(sym.SelSetAutoenablesItems, false)
	m.fill(menu, items)
	return menu
}

// fill adds the entries for items to menu. Main thread.
func (m *Menu) fill(menu objc.ID, items []Item) {
	for _, it := range items {
		if it.IsSeparator() {
			menu.Send(sym.SelAddItem, objc.ID(sym.ClsNSMenuItem).Send(sym.SelSeparatorItem))
			continue
		}
		var action objc.SEL
		var target objc.ID
		switch {
		case len(it.Submenu) > 0:
		case it.Action != "":
			action = objc.RegisterName(it.Action)
		default:
			action, target = selItem, m.target
		}
		mi := objc.ID(sym.ClsNSMenuItem).Send(sym.SelAlloc).Send(sym.SelInitWithTitleActionKeyEquivalent,
			akobjc.NSString(it.Label), action, akobjc.NSString(it.Key))
		if it.Key != "" {
			mods := it.Modifiers
			if mods == 0 {
				mods = Command
			}
			mi.Send(sym.SelSetKeyEquivalentModifierMask, uint(mods))
		}
		if target != 0 {
			m.nextTag++
			m.handlers[m.nextTag] = it.OnClick
			mi.Send(sym.SelSetTarget, target)
			mi.Send(sym.SelSetTag, m.nextTag)
		}
		mi.Send(sym.SelSetEnabled, !it.Disabled)
		mi.Send(sym.SelSetState, state(it.Checked))
		if it.Tooltip != "" {
			mi.Send(sym.SelSetToolTip, akobjc.NSString(it.Tooltip))
		}
		if img := it.Icon.NSImage(IconHeight); img != 0 {
			mi.Send(sym.SelSetImage, img)
			img.Send(sym.SelRelease)
		}
		if len(it.Submenu) > 0 {
			sub := m.build(it.Submenu, it.Label)
			sub.Send(sym.SelSetDelegate, objc.ID(0))
			mi.Send(sym.SelSetSubmenu, sub)
			sub.Send(sym.SelRelease)
		}
		menu.Send(sym.SelAddItem, mi)
		mi.Send(sym.SelRelease)
	}
}
