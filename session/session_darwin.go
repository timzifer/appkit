//go:build darwin

// Package session tells when the user's session changes: the screen is
// locked or unlocked, the screensaver starts or stops, the Mac goes to sleep
// or wakes, the displays sleep or wake, and the user switches to another
// session (fast user switching) or back. For programs that drop secrets when
// the screen locks, pause work during sleep or catch up after a wake.
package session

import (
	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/observe"
)

// Event is a change of the session.
type Event int

// The events. Locking the screen usually comes with ScreensaverStarted or
// ScreensDidSleep, depending on the user's settings; a program that cares
// about the lock listens for ScreenLocked.
const (
	ScreenLocked Event = iota + 1
	ScreenUnlocked
	ScreensaverStarted
	ScreensaverStopped
	WillSleep // the Mac goes to sleep
	DidWake
	ScreensDidSleep
	ScreensDidWake
	SessionResigned // the user switched to another session
	SessionActive   // the user switched back
)

var names = map[Event]string{
	ScreenLocked: "screen locked", ScreenUnlocked: "screen unlocked",
	ScreensaverStarted: "screensaver started", ScreensaverStopped: "screensaver stopped",
	WillSleep: "will sleep", DidWake: "did wake",
	ScreensDidSleep: "screens did sleep", ScreensDidWake: "screens did wake",
	SessionResigned: "session resigned", SessionActive: "session active",
}

func (e Event) String() string {
	if n, ok := names[e]; ok {
		return n
	}
	return "unknown session event"
}

// notifications maps the system's notifications to events. The screen lock
// and the screensaver are distributed notifications; they are delivered
// while the application is inactive too, which a tray or background app
// nearly always is.
var notifications = []struct {
	center observe.Center
	name   string
	event  Event
}{
	{observe.DistributedImmediate, "com.apple.screenIsLocked", ScreenLocked},
	{observe.DistributedImmediate, "com.apple.screenIsUnlocked", ScreenUnlocked},
	{observe.DistributedImmediate, "com.apple.screensaver.didstart", ScreensaverStarted},
	{observe.DistributedImmediate, "com.apple.screensaver.didstop", ScreensaverStopped},
	{observe.Workspace, "NSWorkspaceWillSleepNotification", WillSleep},
	{observe.Workspace, "NSWorkspaceDidWakeNotification", DidWake},
	{observe.Workspace, "NSWorkspaceScreensDidSleepNotification", ScreensDidSleep},
	{observe.Workspace, "NSWorkspaceScreensDidWakeNotification", ScreensDidWake},
	{observe.Workspace, "NSWorkspaceSessionDidResignActiveNotification", SessionResigned},
	{observe.Workspace, "NSWorkspaceSessionDidBecomeActiveNotification", SessionActive},
}

// OnChange calls fn for every session event. fn runs on the library's event
// goroutine, one call at a time. The notifications are delivered through the
// main run loop, so someone has to drive it (mainthread.Run, a host toolkit
// or a tray library); NSApp itself is not needed.
func OnChange(fn func(Event)) (remove func(), err error) {
	q := nsapp.Queue()
	var removers []func()
	removeAll := func() {
		for _, r := range removers {
			r()
		}
	}
	for _, n := range notifications {
		ev := n.event
		r, err := observe.Add(n.center, n.name, func(objc.ID) { q.Push(func() { fn(ev) }) })
		if err != nil {
			removeAll()
			return nil, err
		}
		removers = append(removers, r)
	}
	return removeAll, nil
}
