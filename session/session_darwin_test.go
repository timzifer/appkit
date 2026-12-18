//go:build darwin

package session

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/observe"
	"github.com/timzifer/appkit/internal/sym"
	"github.com/timzifer/appkit/mainthread"
)

func init() { runtime.LockOSThread() }

func TestMain(m *testing.M) {
	code := 1
	if err := mainthread.Run(context.Background(), func(context.Context) error {
		code = m.Run()
		return nil
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// post sends a notification the way the system does: distributed ones to
// every process (this one included), workspace ones to NSWorkspace's center.
func post(t *testing.T, distributed bool, name string) {
	t.Helper()
	mainthread.Do(func() {
		akobjc.WithPool(func() {
			if distributed {
				c := objc.ID(sym.ClsNSDistributedNotificationCenter).Send(sym.SelDefaultCenter)
				c.Send(sym.SelPostNotificationNameObjectUserInfoDeliverImmediately, akobjc.NSString(name), objc.ID(0), objc.ID(0), true)
				return
			}
			c := objc.ID(sym.ClsNSWorkspace).Send(sym.SelSharedWorkspace).Send(sym.SelNotificationCenter)
			c.Send(sym.SelPostNotificationNameObject, akobjc.NSString(name), objc.ID(0))
		})
	})
}

func TestEvents(t *testing.T) {
	got := make(chan Event, 16)
	remove, err := OnChange(func(e Event) {
		if mainthread.IsMainThread() {
			t.Error("callback on the main thread")
		}
		got <- e
	})
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	for _, n := range notifications {
		post(t, n.center != observe.Workspace, n.name)
		select {
		case e := <-got:
			if e != n.event {
				t.Errorf("%s: got %v, want %v", n.name, e, n.event)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no event", n.name)
		}
	}
	remove()
	remove()
	post(t, true, "com.apple.screenIsLocked")
	select {
	case e := <-got:
		t.Errorf("event after remove: %v", e)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestEventNames(t *testing.T) {
	if ScreenLocked.String() != "screen locked" || Event(99).String() != "unknown session event" {
		t.Error(ScreenLocked.String(), Event(99).String())
	}
	if len(names) != len(notifications) {
		t.Errorf("%d names for %d notifications", len(names), len(notifications))
	}
}
