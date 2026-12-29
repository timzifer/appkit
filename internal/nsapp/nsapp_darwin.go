//go:build darwin

// Package nsapp is the one place in the process that calls
// sharedApplication. It creates NSApp from a subclass registered at run time
// (so that consumers such as CEF find the protocols they need), sets the
// application delegate, buffers what arrives before Go handlers exist, and
// falls back to Apple Event handlers when a host owns the delegate.
package nsapp

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/eventq"
	"github.com/timzifer/appkit/internal/loop"
	"github.com/timzifer/appkit/internal/observe"
	"github.com/timzifer/appkit/internal/sym"
)

// Policy is the activation policy. The zero value leaves it alone, which is
// what helper processes want: their Info.plist (LSUIElement) decides.
type Policy int

const (
	PolicyUnchanged Policy = iota
	PolicyRegular
	PolicyAccessory
	PolicyProhibited
)

// NS converts p to NSApplicationActivationPolicy.
func (p Policy) NS() int {
	switch p {
	case PolicyRegular:
		return 0
	case PolicyAccessory:
		return 1
	case PolicyProhibited:
		return 2
	}
	return -1
}

// FromNS converts an NSApplicationActivationPolicy.
func FromNS(v int) Policy {
	switch v {
	case 0:
		return PolicyRegular
	case 1:
		return PolicyAccessory
	case 2:
		return PolicyProhibited
	}
	return PolicyUnchanged
}

// Options configure Install.
type Options struct {
	Policy Policy
}

// Errors.
var (
	ErrIncompatibleApp = errors.New("appkit: NSApp does not meet a requirement")
	ErrForeignDelegate = errors.New("appkit: the application delegate belongs to the host; not available")
)

// IncompatibleError names the class of NSApp and what it lacks.
type IncompatibleError struct {
	Class   string
	Missing string
}

func (e *IncompatibleError) Error() string {
	return fmt.Sprintf("appkit: NSApp (%s) does not provide %s; call app.Require before anything installs NSApp", e.Class, e.Missing)
}

func (e *IncompatibleError) Is(target error) bool { return target == ErrIncompatibleApp }

// Requirement is a protocol or method NSApp has to provide.
type Requirement struct {
	protocol string
	methods  []akobjc.MethodDesc
	sel      string
	types    string
	fn       any
}

// Protocol requires NSApp to adopt the protocol name. methods describe it
// in case the runtime does not know it yet (it is then declared); the
// required ones must be answered by the application class.
func Protocol(name string, methods ...akobjc.MethodDesc) Requirement {
	return Requirement{protocol: name, methods: methods}
}

// Method requires NSApp to answer sel. On the library's own class it is
// implemented by fn (func(self objc.ID, cmd objc.SEL, ...)); types is the
// Objective-C type encoding, needed when the class already exists.
func Method(sel, types string, fn any) Requirement {
	return Requirement{sel: sel, types: types, fn: fn}
}

func (r Requirement) String() string {
	if r.protocol != "" {
		return "protocol " + r.protocol
	}
	return "method -" + r.sel
}

var (
	mu        sync.Mutex
	reqs      []Requirement
	installed objc.ID    // NSApp once Install ran
	ownClass  objc.Class // our subclass, 0 if NSApp is someone else's
	delegate  objc.ID    // our delegate, 0 if the host has its own
	nsAppVar  uintptr    // address of AppKit's NSApp global
	events    *eventq.Queue

	// Main thread only.
	handlingSendEvent bool
	sendEventHooks    []func(ev objc.ID)

	openHandler   func([]*url.URL)
	openBuffer    [][]*url.URL
	reopenHandler func(hasVisibleWindows bool)
	quitHandler   func() bool
	dockMenu      objc.ID
	aeInstalled   bool
)

// Built-in methods of the application subclass.
var (
	selSendEvent     objc.SEL
	selTerminate     objc.SEL
	selIsHandling    objc.SEL
	selSetHandling   objc.SEL
	selShouldTerm    objc.SEL
	selWillTerm      objc.SEL
	selOpenURLs      objc.SEL
	selReopen        objc.SEL
	selDockMenu      objc.SEL
	selSecureRestore objc.SEL
	selHandleAE      objc.SEL
	selReplyTerm     objc.SEL
)

// Queue returns the library's event queue: callbacks to user code never run
// on the main thread.
func Queue() *eventq.Queue {
	mu.Lock()
	defer mu.Unlock()
	if events == nil {
		events = eventq.New()
	}
	return events
}

func emit(fn func()) { Queue().Push(fn) }

// Current returns NSApp without creating it: 0 until someone called
// sharedApplication.
func Current() objc.ID {
	if err := sym.Bind(); err != nil {
		return 0
	}
	mu.Lock()
	if nsAppVar == 0 {
		lib, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err == nil {
			nsAppVar, _ = purego.Dlsym(lib, "NSApp")
		}
	}
	addr := nsAppVar
	mu.Unlock()
	if addr == 0 {
		return 0
	}
	return objc.ID(deref(addr))
}

// deref reads the pointer-sized C global at addr.
func deref(addr uintptr) uintptr {
	return **(**uintptr)(unsafe.Pointer(&addr))
}

// Require registers requirements. Before Install they shape the class Install
// creates; afterwards they are checked (and, on the library's own class,
// added where possible).
func Require(rs ...Requirement) error {
	mu.Lock()
	reqs = append(reqs, rs...)
	app := installed
	mu.Unlock()
	if app == 0 {
		app = Current()
	}
	if app == 0 {
		return nil
	}
	var err error
	if e := onMain(func() { err = satisfy(app, rs) }); e != nil {
		return e
	}
	return err
}

// onMain runs fn on the main thread: inline there, otherwise through the
// main queue, giving up with ErrNoMainLoop if nobody serves it.
func onMain(fn func()) error {
	if dispatch.IsMainThread() {
		dispatch.Do(fn)
		return nil
	}
	if dispatch.DoTimeout(fn, 5*time.Second) != nil {
		return loop.ErrNoMainLoop
	}
	return nil
}

// satisfy checks rs against the existing NSApp, adding to our own class what
// can be added. Main thread.
func satisfy(app objc.ID, rs []Requirement) error {
	cls := realClass(app)
	mu.Lock()
	own := ownClass != 0 && cls == ownClass
	mu.Unlock()
	for _, r := range rs {
		switch {
		case r.protocol != "":
			p := akobjc.DeclareProtocol(r.protocol, r.methods...)
			if akobjc.ConformsTo(cls, p) {
				continue
			}
			if own && answersAll(cls, p) {
				cls.AddProtocol(p)
				continue
			}
			return &IncompatibleError{Class: akobjc.ClassNameOf(app), Missing: r.String()}
		default:
			sel := objc.RegisterName(r.sel)
			if akobjc.RespondsTo(cls, sel) {
				continue
			}
			if own && r.fn != nil && r.types != "" && cls.AddMethod(sel, objc.NewIMP(r.fn), r.types) {
				continue
			}
			return &IncompatibleError{Class: akobjc.ClassNameOf(app), Missing: r.String()}
		}
	}
	return nil
}

// realClass is [obj class]: AppKit observes NSApp with KVO, which swaps
// the isa for a generated subclass that object_getClass reports.
func realClass(obj objc.ID) objc.Class {
	if selClass == 0 {
		selClass = objc.RegisterName("class")
	}
	return objc.Send[objc.Class](obj, selClass)
}

var selClass objc.SEL

func answersAll(cls objc.Class, p *objc.Protocol) bool {
	for _, sel := range akobjc.RequiredMethods(p) {
		if !akobjc.RespondsTo(cls, sel) {
			return false
		}
	}
	return true
}

// Install makes sure NSApp exists, adopting the requirements, and sets the
// delegate unless the host has one. Idempotent; the first call's Options
// win for the policy (later calls with a policy set it again). From a thread
// other than the main one it needs a running main loop.
func Install(opts Options) (objc.ID, error) {
	if err := sym.Bind(); err != nil {
		return 0, err
	}
	var app objc.ID
	var err error
	if e := onMain(func() { app, err = install(opts) }); e != nil {
		return 0, e
	}
	return app, err
}

func install(opts Options) (objc.ID, error) {
	mu.Lock()
	app := installed
	rs := append([]Requirement(nil), reqs...)
	mu.Unlock()

	if app == 0 {
		app = Current()
		if app == 0 {
			var err error
			if app, err = create(rs); err != nil {
				return 0, err
			}
		} else if err := satisfy(app, rs); err != nil {
			return 0, err
		}
		if err := setDelegate(app); err != nil {
			return 0, err
		}
		mu.Lock()
		installed = app
		mu.Unlock()
	}
	if p := opts.Policy.NS(); p >= 0 {
		app.Send(sym.SelSetActivationPolicy, p)
	}
	return app, nil
}

// create registers the subclass and calls sharedApplication on it.
func create(rs []Requirement) (objc.ID, error) {
	registerSelectors()
	def := akobjc.ClassDef{
		Name:  observe.UniqueName("GoAppKitApplication"),
		Super: sym.ClsNSApplication,
		Methods: []objc.MethodDef{
			{Cmd: selSendEvent, Fn: sendEvent},
			{Cmd: selTerminate, Fn: terminate},
			{Cmd: selIsHandling, Fn: func(objc.ID, objc.SEL) bool { return handlingSendEvent }},
			{Cmd: selSetHandling, Fn: func(_ objc.ID, _ objc.SEL, v bool) { handlingSendEvent = v }},
		},
	}
	for _, r := range rs {
		switch {
		case r.protocol != "":
			akobjc.DeclareProtocol(r.protocol, r.methods...)
			def.Protocols = append(def.Protocols, r.protocol)
		case r.fn != nil:
			def.Methods = append(def.Methods, objc.MethodDef{Cmd: objc.RegisterName(r.sel), Fn: r.fn})
		}
	}
	cls, err := akobjc.RegisterClass(def)
	if err != nil {
		return 0, err
	}
	mu.Lock()
	ownClass = cls
	mu.Unlock()
	app := objc.ID(cls).Send(sym.SelSharedApplication)
	if realClass(app) != cls {
		// Lost a race with code outside the library: check what we got.
		mu.Lock()
		ownClass = 0
		mu.Unlock()
		return app, satisfy(app, rs)
	}
	// A required method that is neither ours nor implemented by fn is
	// reported now rather than when the consumer first calls it.
	return app, satisfy(app, rs)
}

// sendEvent: keeps the "inside sendEvent:" flag CefAppProtocol asks about.
// It is saved and restored, not cleared: nested event loops come back
// through here while the outer event is still being dispatched.
func sendEvent(self objc.ID, cmd objc.SEL, ev objc.ID) {
	was := handlingSendEvent
	handlingSendEvent = true
	for _, h := range sendEventHooks {
		h(ev)
	}
	akobjc.SendSuper(self, ownClass, cmd, ev)
	handlingSendEvent = was
}

// terminate: is ignored while the handler of OnQuit has not answered. AppKit
// would end the process at once, without asking the delegate again.
func terminate(self objc.ID, cmd objc.SEL, sender objc.ID) {
	if !loop.Asking() {
		akobjc.SendSuper(self, ownClass, cmd, sender)
	}
}

// OnSendEvent adds a hook that runs on the main thread, synchronously,
// before NSApp dispatches each event. It only works on the library's own
// class.
func OnSendEvent(hook func(ev objc.ID)) error {
	var err error
	if e := onMain(func() {
		mu.Lock()
		own := ownClass != 0 && installed != 0 && realClass(installed) == ownClass
		mu.Unlock()
		if !own {
			err = &IncompatibleError{Class: akobjc.ClassNameOf(Current()), Missing: "a sendEvent: hook (NSApp is not appkit's class)"}
			return
		}
		sendEventHooks = append(sendEventHooks, hook)
	}); e != nil {
		return e
	}
	return err
}

func registerSelectors() {
	if selSendEvent != 0 {
		return
	}
	selSendEvent = objc.RegisterName("sendEvent:")
	selTerminate = objc.RegisterName("terminate:")
	selIsHandling = objc.RegisterName("isHandlingSendEvent")
	selSetHandling = objc.RegisterName("setHandlingSendEvent:")
	selShouldTerm = objc.RegisterName("applicationShouldTerminate:")
	selWillTerm = objc.RegisterName("applicationWillTerminate:")
	selOpenURLs = objc.RegisterName("application:openURLs:")
	selReopen = objc.RegisterName("applicationShouldHandleReopen:hasVisibleWindows:")
	selDockMenu = objc.RegisterName("applicationDockMenu:")
	selSecureRestore = objc.RegisterName("applicationSupportsSecureRestorableState:")
	selHandleAE = objc.RegisterName("handleEvent:withReplyEvent:")
	selReplyTerm = objc.RegisterName("goAppKitReplyToShouldTerminate:")
}

// NSApplicationTerminateReply.
const (
	terminateCancel = 0
	terminateNow    = 1
	terminateLater  = 2
)

// setDelegate installs our delegate unless the host has one. Main thread.
func setDelegate(app objc.ID) error {
	if app.Send(sym.SelDelegate) != 0 {
		return nil // foreign: Apple Event handlers are installed on demand
	}
	registerSelectors()
	cls, err := akobjc.RegisterClass(akobjc.ClassDef{
		Name:      observe.UniqueName("GoAppKitDelegate"),
		Super:     sym.ClsNSObject,
		Protocols: []string{"NSApplicationDelegate"},
		Methods: []objc.MethodDef{
			{Cmd: selShouldTerm, Fn: func(objc.ID, objc.SEL, objc.ID) uint { return shouldTerminate() }},
			{Cmd: selWillTerm, Fn: func(objc.ID, objc.SEL, objc.ID) {
				if code, ok := loop.ExitCode(); ok && code != 0 {
					os.Exit(code)
				}
			}},
			{Cmd: selOpenURLs, Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, urls objc.ID) {
				deliverOpen(urlsOf(urls))
			}},
			{Cmd: selReopen, Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, visible bool) bool {
				deliverReopen(visible)
				return true
			}},
			{Cmd: selDockMenu, Fn: func(objc.ID, objc.SEL, objc.ID) objc.ID { return dockMenu }},
			{Cmd: selSecureRestore, Fn: func(objc.ID, objc.SEL, objc.ID) bool { return true }},
			{Cmd: selReplyTerm, Fn: func(_ objc.ID, _ objc.SEL, no objc.ID) {
				app.Send(sym.SelReplyToApplicationShouldTerminate, no == 0)
			}},
		},
	})
	if err != nil {
		return err
	}
	d := objc.ID(cls).Send(sym.SelAlloc).Send(sym.SelInit) // owned for the process lifetime
	app.Send(sym.SelSetDelegate, d)
	mu.Lock()
	delegate = d
	mu.Unlock()
	return nil
}

// shouldTerminate asks the handler of OnQuit, if there is one, and then Run's
// function to return. Main thread.
func shouldTerminate() uint {
	mu.Lock()
	h := quitHandler
	mu.Unlock()
	if h != nil {
		switch loop.Ask() {
		case loop.AskNow:
			// Not on the event goroutine: the answer may take minutes.
			go func() {
				quit := h()
				switch {
				case !loop.Answered(): // Run's function returned meanwhile, and Run has replied
				case !quit:
					replyTerminate(false)
				case !loop.ShouldTerminate():
					replyTerminate(true) // no Run that would reply when its function is back
				}
			}()
			return terminateLater
		case loop.AskedAlready:
			return terminateCancel // the first quit is still waiting for its answer
		}
	}
	if loop.ShouldTerminate() {
		return terminateLater
	}
	return terminateNow
}

// OnQuit sets the handler that is asked before the application quits. Needs
// the library's delegate.
func OnQuit(h func() bool) error {
	if !OwnDelegate() {
		return ErrForeignDelegate
	}
	mu.Lock()
	quitHandler = h
	mu.Unlock()
	return nil
}

// ReplyTerminate lets a quit that applicationShouldTerminate: put on hold
// proceed. Safe from any goroutine.
func ReplyTerminate() { replyTerminate(true) }

// replyTerminate answers a quit that is on hold. Safe from any goroutine. The reply goes through a run loop source
// (performSelectorOnMainThread) rather than the main dispatch queue: while the quit is
// on hold, AppKit runs a modal loop, possibly inside a main-queue block
// (terminate: called from mainthread.Do), and the serial main queue would
// never get to the reply.
func replyTerminate(quit bool) {
	mu.Lock()
	d := delegate
	mu.Unlock()
	if d == 0 {
		return
	}
	no := objc.ID(0)
	if !quit {
		no = d // any object will do
	}
	PerformOnMain(d, selReplyTerm, no)
}

// PerformOnMain sends sel to obj on the main thread, also while a modal dialog
// or a menu is open. It does not wait. Safe from any goroutine.
func PerformOnMain(obj objc.ID, sel objc.SEL, arg objc.ID) {
	akobjc.WithPool(func() {
		modes := objc.ID(sym.ClsNSMutableArray).Send(sym.SelArray)
		// Named one by one: the common-modes pseudo mode did not fire
		// while the quit was on hold (measured on macOS 27).
		for _, m := range []string{"kCFRunLoopDefaultMode", "NSModalPanelRunLoopMode", "NSEventTrackingRunLoopMode"} {
			modes.Send(sym.SelAddObject, akobjc.NSString(m))
		}
		obj.Send(sym.SelPerformSelectorOnMainThreadWithObjectWaitUntilDoneModes, sel, arg, false, modes)
	})
}

// OwnDelegate reports whether the application delegate is the library's.
func OwnDelegate() bool {
	mu.Lock()
	defer mu.Unlock()
	return delegate != 0
}

func urlsOf(arr objc.ID) []*url.URL {
	n := objc.Send[uint](arr, sym.SelCount)
	out := make([]*url.URL, 0, n)
	for i := uint(0); i < n; i++ {
		s := akobjc.GoString(arr.Send(sym.SelObjectAtIndex, i).Send(sym.SelAbsoluteString))
		if u, err := url.Parse(s); err == nil {
			out = append(out, u)
		}
	}
	return out
}

// deliverOpen hands URLs to the handler, or buffers them until there is one:
// on a cold start by a double click, odoc/GURL arrive during launch, before
// any Go code had a chance to register.
func deliverOpen(urls []*url.URL) {
	if len(urls) == 0 {
		return
	}
	mu.Lock()
	h := openHandler
	if h == nil {
		openBuffer = append(openBuffer, urls)
	}
	mu.Unlock()
	if h != nil {
		emit(func() { h(urls) })
	}
}

func deliverReopen(visible bool) {
	mu.Lock()
	h := reopenHandler
	mu.Unlock()
	if h != nil {
		emit(func() { h(visible) })
	}
}

// OnOpen sets the handler for opened files and URLs and replays what arrived
// before. With a host's delegate it installs Apple Event handlers for odoc
// and GURL instead.
func OnOpen(h func([]*url.URL)) error {
	if err := ensureAppleEvents(); err != nil {
		return err
	}
	mu.Lock()
	openHandler = h
	buf := openBuffer
	openBuffer = nil
	mu.Unlock()
	for _, urls := range buf {
		emit(func() { h(urls) })
	}
	return nil
}

// OnReopen sets the handler for a click on the Dock icon of a running app.
func OnReopen(h func(hasVisibleWindows bool)) error {
	if err := ensureAppleEvents(); err != nil {
		return err
	}
	mu.Lock()
	reopenHandler = h
	mu.Unlock()
	return nil
}

// SetDockMenu sets the menu applicationDockMenu: returns (retained by the
// caller). Needs the library's delegate.
func SetDockMenu(menu objc.ID) error {
	if !OwnDelegate() {
		return ErrForeignDelegate
	}
	return onMain(func() { dockMenu = menu })
}

// Apple Event codes (FourCharCode).
const (
	aeClassCore  = 0x61657674 // 'aevt'
	aeOpenDocs   = 0x6F646F63 // 'odoc'
	aeReopen     = 0x72617070 // 'rapp'
	aeClassGURL  = 0x4755524C // 'GURL'
	aeGetURL     = 0x4755524C // 'GURL'
	keyDirectObj = 0x2D2D2D2D // '----'
)

// ensureAppleEvents installs odoc/GURL/rapp handlers when a host owns the
// delegate. AppKit installs its own in finishLaunching, so ours go in after
// that: right away if the app is launched, otherwise on
// NSApplicationWillFinishLaunchingNotification, which still comes before the
// launch's odoc/GURL are dispatched.
func ensureAppleEvents() error {
	if err := sym.Bind(); err != nil {
		return err
	}
	if OwnDelegate() {
		return nil
	}
	var err error
	if e := onMain(func() {
		if aeInstalled {
			return
		}
		aeInstalled = true
		app := Current()
		if app != 0 && objc.Send[bool](app, sym.SelIsRunning) {
			err = installAppleEvents()
			return
		}
		var remove func()
		remove, err = observe.Add(observe.Local, "NSApplicationWillFinishLaunchingNotification", func(objc.ID) {
			if e := installAppleEvents(); e != nil {
				fmt.Fprintln(os.Stderr, e)
			}
			remove()
		})
	}); e != nil {
		return e
	}
	return err
}

func installAppleEvents() error {
	registerSelectors()
	cls, err := akobjc.RegisterClass(akobjc.ClassDef{
		Name:  observe.UniqueName("GoAppKitAppleEvents"),
		Super: sym.ClsNSObject,
		Methods: []objc.MethodDef{{Cmd: selHandleAE, Fn: func(_ objc.ID, _ objc.SEL, ev, _ objc.ID) {
			handleAppleEvent(ev)
		}}},
	})
	if err != nil {
		return err
	}
	h := objc.ID(cls).Send(sym.SelAlloc).Send(sym.SelInit)
	mgr := objc.ID(sym.ClsNSAppleEventManager).Send(sym.SelSharedAppleEventManager)
	for _, code := range [][2]uint32{{aeClassCore, aeOpenDocs}, {aeClassGURL, aeGetURL}, {aeClassCore, aeReopen}} {
		mgr.Send(sym.SelSetEventHandlerAndSelectorForEventClassAndEventID, h, selHandleAE, code[0], code[1])
	}
	return nil
}

func handleAppleEvent(ev objc.ID) {
	class := objc.Send[uint32](ev, sym.SelEventClass)
	id := objc.Send[uint32](ev, sym.SelEventID)
	direct := ev.Send(sym.SelParamDescriptorForKeyword, uint32(keyDirectObj))
	if direct == 0 && id != aeReopen {
		return
	}
	switch {
	case class == aeClassGURL && id == aeGetURL:
		if u, err := url.Parse(akobjc.GoString(direct.Send(sym.SelStringValue))); err == nil {
			deliverOpen([]*url.URL{u})
		}
	case class == aeClassCore && id == aeOpenDocs:
		var urls []*url.URL
		n := objc.Send[int](direct, sym.SelNumberOfItems)
		for i := 1; i <= n; i++ { // descriptor lists count from 1
			s := akobjc.GoString(direct.Send(sym.SelDescriptorAtIndex, i).Send(sym.SelFileURLValue).Send(sym.SelAbsoluteString))
			if u, err := url.Parse(s); err == nil && strings.HasPrefix(s, "file:") {
				urls = append(urls, u)
			}
		}
		deliverOpen(urls)
	case class == aeClassCore && id == aeReopen:
		deliverReopen(false)
	}
}
