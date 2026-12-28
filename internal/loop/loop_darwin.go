//go:build darwin

// Package loop holds the one decision every user of the main thread has to
// agree on: who drives the main run loop. It records the claim twice, in Go
// (for this copy of the library) and on NSApp itself (for every other copy
// in the process: a /v2, a fork, or code that is not Go), and it coordinates
// quitting between the application delegate and mainthread.Run.
package loop

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

// Mode says who drives the main run loop.
type Mode int

const (
	// None: nobody has claimed the loop, and NSApp is not running.
	None Mode = iota
	// Owned: mainthread.Run drives [NSApp run].
	Owned
	// Hosted: someone else runs [NSApp run] (Fyne, Wails, a Cocoa app).
	Hosted
	// External: the host pumps through mainthread.Drain.
	External
)

func (m Mode) String() string {
	switch m {
	case None:
		return "none"
	case Owned:
		return "owned"
	case Hosted:
		return "hosted"
	case External:
		return "external"
	}
	return fmt.Sprintf("Mode(%d)", int(m))
}

// Errors, re-exported by mainthread.
var (
	ErrNotMainThread = errors.New("appkit: must be called on the main thread; lock it with runtime.LockOSThread in an init function of package main")
	ErrLoopOwned     = errors.New("appkit: the main run loop is already driven by someone else")
	ErrTerminated    = errors.New("appkit: the application was asked to quit")
	ErrNoMainLoop    = errors.New("appkit: nobody runs the main run loop; call mainthread.Run from the main goroutine, or run a host toolkit's loop")
)

// OwnedError is ErrLoopOwned with the owner's name.
type OwnedError struct {
	Mode  Mode
	Owner string
}

func (e *OwnedError) Error() string {
	return fmt.Sprintf("appkit: the main run loop is already driven (%s) by %s", e.Mode, e.Owner)
}

func (e *OwnedError) Is(target error) bool { return target == ErrLoopOwned }

// markerKey is the association key on NSApp. It must never change: every
// version of the library, and anything else that wants to take part, finds
// the claim under it.
const markerKey = "github.com/timzifer/appkit/loop.owner"

var (
	mu    sync.Mutex
	mode  Mode
	owner string
)

// Claim moves the loop out of None into m on behalf of who. It must run on
// the main thread with NSApp installed (app != 0).
func Claim(app objc.ID, m Mode, who string) error {
	mu.Lock()
	defer mu.Unlock()
	if mode != None {
		return &OwnedError{Mode: mode, Owner: owner}
	}
	if om, ow, ok := readMarker(app); ok {
		return &OwnedError{Mode: om, Owner: ow}
	}
	if objc.Send[bool](app, sym.SelIsRunning) {
		return &OwnedError{Mode: Hosted, Owner: "the host application ([NSApp run] is already running)"}
	}
	mode, owner = m, who
	akobjc.SetAssociated(app, markerKey, akobjc.NSString(fmt.Sprintf("%d|%s", m, who)), akobjc.AssociateRetain)
	return nil
}

// Release returns an Owned claim to None once Run is over, so that a later
// Run in the same process (tests) can claim again.
func Release(app objc.ID) {
	mu.Lock()
	defer mu.Unlock()
	mode, owner = None, ""
	if app != 0 {
		akobjc.SetAssociated(app, markerKey, 0, akobjc.AssociateRetain)
	}
}

func readMarker(app objc.ID) (Mode, string, bool) {
	if app == 0 {
		return None, "", false
	}
	s := akobjc.GoString(akobjc.Associated(app, markerKey))
	m, who, ok := strings.Cut(s, "|")
	if !ok {
		return None, "", false
	}
	var n int
	if _, err := fmt.Sscan(m, &n); err != nil {
		return None, "", false
	}
	return Mode(n), who, true
}

// Current reports the mode. What actually runs wins over what was recorded:
// a running NSApp without a claim is Hosted, and a claim by another copy of
// the library counts as well.
func Current(app objc.ID) (Mode, string) {
	mu.Lock()
	m, who := mode, owner
	mu.Unlock()
	if m != None {
		return m, who
	}
	if om, ow, ok := readMarker(app); ok {
		return om, ow
	}
	if app != 0 && objc.Send[bool](app, sym.SelIsRunning) {
		return Hosted, "the host application"
	}
	return None, ""
}

// Quitting: applicationShouldTerminate: asks Run's fn to return (by ending
// its ctx) and answers NSTerminateLater; once fn is back, Run replies YES.

var (
	termMu      sync.Mutex
	termCancel  context.CancelCauseFunc
	termPending bool
	termAsking  bool // the handler of OnQuit has not answered yet
	termDone    bool
	termCode    int
)

// StartRun records the cancel function of Run's context.
func StartRun(cancel context.CancelCauseFunc) {
	termMu.Lock()
	defer termMu.Unlock()
	termCancel, termPending, termAsking, termDone, termCode = cancel, false, false, false, 0
}

// Question says whether the handler of OnQuit is to be asked.
type Question int

const (
	AskNow       Question = iota
	AskedAlready          // and not answered yet
	NoQuestion            // it was answered with yes, or Run's fn has returned
)

// Ask is called before the handler of OnQuit.
func Ask() Question {
	termMu.Lock()
	defer termMu.Unlock()
	if termAsking {
		return AskedAlready
	}
	if termPending || termDone {
		return NoQuestion
	}
	termAsking = true
	return AskNow
}

// Asking reports whether the handler of OnQuit has not answered yet.
func Asking() bool {
	termMu.Lock()
	defer termMu.Unlock()
	return termAsking
}

// Answered is called behind the handler of OnQuit. It reports whether the
// answer still matters.
func Answered() bool {
	termMu.Lock()
	defer termMu.Unlock()
	was := termAsking
	termAsking = false
	return was
}

// ShouldTerminate is called by the delegate's applicationShouldTerminate:.
// It reports whether Run takes care of the reply (NSTerminateLater).
func ShouldTerminate() bool {
	termMu.Lock()
	defer termMu.Unlock()
	if termCancel == nil || termDone {
		return false
	}
	if !termPending {
		termPending = true
		termCancel(ErrTerminated)
	}
	return true
}

// FinishRun is called by Run on the main thread once fn returned. It
// reports whether a quit is waiting for its reply; exitCode is what the
// process ends with when AppKit then terminates it.
func FinishRun(exitCode int) (reply bool) {
	termMu.Lock()
	defer termMu.Unlock()
	if termAsking { // fn returned by itself: nobody waits for the answer any more
		termAsking, termPending = false, true
	}
	termDone = true
	termCode = exitCode
	termCancel = nil
	return termPending
}

// ExitCode is the code the process ends with in applicationWillTerminate:,
// and whether Run asked for it.
func ExitCode() (int, bool) {
	termMu.Lock()
	defer termMu.Unlock()
	return termCode, termPending && termDone
}
