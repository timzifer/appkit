//go:build darwin

// Package menu builds an NSMenu from a tree of values: for a status item
// (systray), the Dock menu and the main menu (package app), or a context
// menu.
//
// Menus are values. To change one, build the new tree, create a new Menu and
// Release the old one. Click callbacks never run on the main thread: they go
// through a queue (Options.Dispatch), so a slow handler cannot block AppKit.
package menu

import (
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
}

// Menu is a built NSMenu and the Go handlers its items call.
type Menu struct {
	ns       objc.ID // retained NSMenu
	target   objc.ID // retained target and delegate
	handlers map[int]func()
	opts     Options
	nextTag  int
}

var (
	classOnce sync.Once
	classErr  error
	class     objc.Class
	selItem   objc.SEL
	selOpen   objc.SEL

	// menus maps a target to its Menu. Main thread only.
	menus = map[objc.ID]*Menu{}
)

func register() error {
	if err := sym.Bind(); err != nil {
		return err
	}
	selItem = objc.RegisterName("itemClicked:")
	selOpen = objc.RegisterName("menuWillOpen:")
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
					m.emit(m.opts.OnWillOpen)
				}
			}},
		},
	})
	return classErr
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
		m.ns.Send(sym.SelSetDelegate, m.target)
	})
	return m, nil
}

// ID returns the NSMenu. It stays valid until Release.
func (m *Menu) ID() objc.ID { return m.ns }

// Release frees the menu. Safe to call more than once and on nil.
func (m *Menu) Release() {
	if m == nil {
		return
	}
	dispatch.Do(func() {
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
	})
}

func (m *Menu) emit(fn func()) {
	if fn != nil {
		m.opts.Dispatch(fn)
	}
}

// build returns a retained NSMenu for items. Main thread.
func (m *Menu) build(items []Item, title string) objc.ID {
	menu := objc.ID(sym.ClsNSMenu).Send(sym.SelAlloc).Send(sym.SelInitWithTitle, akobjc.NSString(title))
	menu.Send(sym.SelSetAutoenablesItems, false)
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
		state := 0
		if it.Checked {
			state = 1
		}
		mi.Send(sym.SelSetState, state)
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
	return menu
}
