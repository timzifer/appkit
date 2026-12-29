//go:build darwin

// Package mainthread decides who drives the main run loop and brings work
// onto the main thread.
//
// There is one main thread, one NSApp and one main run loop per process, and
// exactly one party may drive it. The loop moves out of None exactly once:
//
//	None ─┬─ Run(ctx, fn) ────────────► Owned     [NSApp run], the library drives it
//	      ├─ a host runs [NSApp run] ─► Hosted    Fyne, Wails, a Cocoa application
//	      └─ ExternalPump() ──────────► External  the host pumps through Drain
//
// Work reaches the main thread the same way in all three modes, through the
// main dispatch queue (Do, Async, After), so no caller needs to know who
// pumps.
//
// The package has no init function and locks no thread by itself. Programs
// that call Run lock the main goroutine in package main:
//
//	func init() { runtime.LockOSThread() }
package mainthread

import (
	"context"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/loop"
	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/observe"
	"github.com/timzifer/appkit/internal/sym"
)

// State says who drives the main run loop.
type State = loop.Mode

// States.
const (
	None     = loop.None
	Owned    = loop.Owned
	Hosted   = loop.Hosted
	External = loop.External
)

// Errors.
var (
	// ErrNotMainThread: Run, ExternalPump and Drain need the process main
	// thread. Lock it in an init function of package main.
	ErrNotMainThread = loop.ErrNotMainThread
	// ErrLoopOwned: someone else already drives the loop. The error is an
	// *OwnedError naming the owner.
	ErrLoopOwned = loop.ErrLoopOwned
	// ErrNoMainLoop: the main queue did not answer; nobody drives the loop.
	ErrNoMainLoop = loop.ErrNoMainLoop
	// ErrTimeout is returned by DoTimeout.
	ErrTimeout = dispatch.ErrTimeout
	// ErrTerminated is the cause (context.Cause) of Run's context when the
	// application was asked to quit: Cmd-Q, Quit in the Dock menu, logout,
	// shutdown.
	ErrTerminated = loop.ErrTerminated
)

// OwnedError is ErrLoopOwned with the owner's name.
type OwnedError = loop.OwnedError

// IsMainThread reports whether the caller runs on the process main thread.
func IsMainThread() bool { return dispatch.IsMainThread() }

// Do runs fn on the main thread and waits for it, inside an autorelease
// pool. On the main thread it runs fn inline. A panic in fn is re-raised in
// the caller. Do blocks forever if nobody drives the main loop; use
// DoTimeout where that can happen.
func Do(fn func()) { dispatch.Do(fn) }

// DoTimeout is Do with an upper bound on how long to wait for the main queue
// to pick fn up. On timeout fn is dropped, will not run later, and
// ErrTimeout is returned.
func DoTimeout(fn func(), timeout time.Duration) error { return dispatch.DoTimeout(fn, timeout) }

// Async queues fn on the main thread without waiting, also when called there.
// Functions run in the order of the calls, together with those of Do from other
// threads. However many are queued, events are handled in between. A panic in fn
// crashes the program, as an unrecovered panic in a goroutine would.
func Async(fn func()) { dispatch.Async(fn) }

// After queues fn on the main thread once d has passed (dispatch_after).
// This is the shape of CEF's OnScheduleMessagePumpWork(delay).
func After(d time.Duration, fn func()) { dispatch.After(d, fn) }

// Mode reports who drives the main run loop. What runs wins over what was
// recorded: an NSApp that runs without a claim reports Hosted, and a claim
// by another copy of the library (a /v2, a fork) counts as well.
func Mode() State {
	m, _ := current()
	return m
}

// Owner names who claimed the loop: this or another copy of the library
// (with its module version), or the host. "" in None.
func Owner() string {
	_, o := current()
	return o
}

func current() (State, string) {
	if sym.Bind() != nil {
		return None, ""
	}
	return loop.Current(nsapp.Current())
}

var (
	ownerOnce sync.Once
	owner     string
)

// ownerName names this copy of the library in ErrLoopOwned messages of
// other copies.
func ownerName(what string) string {
	ownerOnce.Do(func() {
		owner = "github.com/timzifer/appkit"
		if bi, ok := debug.ReadBuildInfo(); ok {
			for _, m := range bi.Deps {
				if m.Path == owner {
					owner += "@" + m.Version
				}
			}
		}
	})
	return owner + " " + what
}

// Run makes the library the owner of the main loop (None → Owned), installs
// NSApp if nobody did yet, runs fn on a goroutine of its own and drives
// [NSApp run] on the calling (main) thread until fn returns.
//
// Ending ctx is how fn is asked to return. The loop stops only after fn is
// back, since fn may still need the main thread on its way out. Modal dialogs
// that are open then are ended: runModal returns NSModalResponseStop.
//
// When the application is asked to quit (Cmd-Q, Quit in the Dock, the quit
// Apple Event at logout or shutdown), ctx ends with cause ErrTerminated and
// the quit is put on hold (NSTerminateLater). Once fn returns, the quit
// proceeds and AppKit ends the process: Run does not return then, so
// everything that has to be cleaned up belongs in fn. The exit status is 0,
// or 1 if fn returned an error.
func Run(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := sym.Bind(); err != nil {
		return err
	}
	if !dispatch.IsMainThread() {
		return ErrNotMainThread
	}
	app, err := nsapp.Install(nsapp.Options{})
	if err != nil {
		return err
	}
	if err := loop.Claim(app, loop.Owned, ownerName("mainthread.Run")); err != nil {
		return err
	}
	defer loop.Release(app)

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	loop.StartRun(cancel)

	var fnErr error
	done, returned := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		fnErr = fn(ctx)
	}()
	go func() {
		<-done
		code := 0
		if fnErr != nil {
			code = 1
		}
		if loop.FinishRun(code) {
			// A quit is on hold: let it proceed. AppKit calls
			// applicationWillTerminate: and exits.
			nsapp.ReplyTerminate()
			return
		}
		keepStopping(app, returned)
	}()

	app.Send(sym.SelRun)
	stopMu.Lock()
	stopping.Store(0)
	close(returned)
	stopMu.Unlock()

	<-done // closed already; orders the read of fnErr for the race detector
	return fnErr
}

const nsEventTypeApplicationDefined = 15

// stopEvery is the time between two attempts of keepStopping.
const stopEvery = 50 * time.Millisecond

var (
	stopperOnce sync.Once
	stopper     objc.ID // sends stop: when told to, 0 if its class was refused
	selStopNow  objc.SEL

	// stopping is the application whose run is to end, or 0. A message of
	// keepStopping that comes after that must not stop the next Run.
	stopping atomic.Uintptr
	stopMu   sync.Mutex  // so that nobody sets stopping for a Run that has returned
	stopSent atomic.Bool // the message is on its way
)

// keepStopping stops app until returned is closed. While a modal dialog is
// open, stop: ends the dialog and not the application, and the handler may
// show another one. The messages do not go through the main dispatch queue:
// if the dialog was opened from there, the queue waits for it.
func keepStopping(app objc.ID, returned <-chan struct{}) {
	stopperOnce.Do(func() {
		selStopNow = objc.RegisterName("goAppKitStop")
		cls, err := akobjc.RegisterClass(akobjc.ClassDef{
			Name:  observe.UniqueName("GoAppKitStopper"),
			Super: sym.ClsNSObject,
			Methods: []objc.MethodDef{{Cmd: selStopNow, Fn: func(objc.ID, objc.SEL) {
				stopSent.Store(false)
				if app := objc.ID(stopping.Load()); app != 0 {
					stop(app)
				}
			}}},
		})
		if err == nil {
			stopper = objc.ID(cls).Send(sym.SelAlloc).Send(sym.SelInit) // owned for the process lifetime
		}
	})
	if stopper == 0 {
		dispatch.Async(func() { stop(app) })
		return
	}
	stopMu.Lock()
	select {
	case <-returned: // somebody else has stopped it, and the next Run may be on
		stopMu.Unlock()
		return
	default:
	}
	stopping.Store(uintptr(app))
	stopMu.Unlock()
	tick := time.NewTicker(stopEvery)
	defer tick.Stop()
	for {
		if stopSent.CompareAndSwap(false, true) {
			nsapp.PerformOnMain(stopper, selStopNow, 0)
		}
		select {
		case <-returned:
			return
		case <-tick.C:
		}
	}
}

// stop ends -[NSApplication run]. stop: only takes effect after the next
// event, so post an empty one.
func stop(app objc.ID) {
	app.Send(sym.SelStop, objc.ID(0))
	ev := objc.ID(sym.ClsNSEvent).Send(
		sym.SelOtherEventWithTypeLocationModifierFlagsTimestampWindowNumberContextSubtypeData1Data2,
		uint(nsEventTypeApplicationDefined), sym.Point{}, uint(0), float64(0), 0, objc.ID(0), int16(0), 0, 0,
	)
	app.Send(sym.SelPostEventAtStart, ev, true)
}

// ExternalPump declares that the caller drives the main thread with a loop
// of its own and calls Drain regularly (None → External). It installs NSApp
// if nobody did yet. Must be called on the main thread.
//
// Prefer Run where possible: with External nobody serves the main queue
// between two Drain calls.
func ExternalPump() error {
	if err := sym.Bind(); err != nil {
		return err
	}
	if !dispatch.IsMainThread() {
		return ErrNotMainThread
	}
	app, err := nsapp.Install(nsapp.Options{})
	if err != nil {
		return err
	}
	return loop.Claim(app, loop.External, ownerName("mainthread.ExternalPump"))
}

const (
	nsEventMaskAny  = ^uint64(0)
	defaultDrainMax = 128

	cfRunLoopRunHandledSource = 4
)

// Drain dispatches up to max pending AppKit events (128 if max <= 0) without
// waiting, then runs the main queue and the run loop's other sources until
// nothing is left. It reports whether the event budget ran out, so the
// caller can schedule the next pass right away. On any thread but the main
// one it does nothing.
func Drain(max int) (more bool) {
	if sym.Bind() != nil || !dispatch.IsMainThread() {
		return false
	}
	if max <= 0 {
		max = defaultDrainMax
	}
	app := nsapp.Current()
	dispatch.Do(func() {
		if app != 0 {
			past := objc.ID(sym.ClsNSDate).Send(sym.SelDistantPast)
			mode := objc.ID(sym.DefaultRunLoopMode)
			more = true
			for range max {
				ev := app.Send(sym.SelNextEventMatchingMaskUntilDateInModeDequeue, nsEventMaskAny, past, mode, true)
				if ev == 0 {
					more = false
					break
				}
				app.Send(sym.SelSendEvent, ev)
			}
			app.Send(sym.SelUpdateWindows)
		}
		// Events alone do not guarantee the main queue ran: serve it, and
		// timers, until the run loop has nothing left to handle.
		for range max {
			if sym.CFRunLoopRunInMode(sym.DefaultRunLoopMode, 0, true) != cfRunLoopRunHandledSource {
				break
			}
		}
	})
	return more
}
