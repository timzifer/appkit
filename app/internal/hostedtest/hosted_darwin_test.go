//go:build darwin

// Package hostedtest plays a host toolkit (Fyne, Wails, a Cocoa app) that
// created a plain NSApp with its own delegate and runs [NSApp run] itself.
// The library must adapt, never replace, and report what it cannot do.
package hostedtest

import (
	"context"
	"errors"
	"net/url"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/app"
	"github.com/timzifer/appkit/mainthread"
	"github.com/timzifer/appkit/menu"

	"github.com/timzifer/appkit/internal/sym"
)

func init() { runtime.LockOSThread() }

var hostApp objc.ID

func TestMain(m *testing.M) {
	if err := sym.Bind(); err != nil {
		panic(err)
	}
	hostApp = objc.ID(sym.ClsNSApplication).Send(sym.SelSharedApplication)
	hostDelegate := objc.ID(sym.ClsNSObject).Send(sym.SelAlloc).Send(sym.SelInit)
	hostApp.Send(sym.SelSetDelegate, hostDelegate)

	code := 1
	// Start the tests from inside the host's loop: only then is NSApp
	// running, which is what Hosted means.
	mainthread.Async(func() { go runTests(m, &code) })
	hostApp.Send(sym.SelRun)
	os.Exit(code)
}

func runTests(m *testing.M, code *int) {
	*code = m.Run()
	mainthread.Async(func() {
		hostApp.Send(sym.SelStop, objc.ID(0))
		ev := objc.ID(sym.ClsNSEvent).Send(
			sym.SelOtherEventWithTypeLocationModifierFlagsTimestampWindowNumberContextSubtypeData1Data2,
			uint(15), sym.Point{}, uint(0), float64(0), 0, objc.ID(0), int16(0), 0, 0)
		hostApp.Send(sym.SelPostEventAtStart, ev, true)
	})
}

func TestModeHosted(t *testing.T) {
	if m := mainthread.Mode(); m != mainthread.Hosted {
		t.Fatalf("Mode = %v, want hosted", m)
	}
}

func TestInstallAdoptsHostApp(t *testing.T) {
	a, err := app.Install(app.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a != hostApp {
		t.Fatal("Install replaced the host's NSApp")
	}
	var d objc.ID
	mainthread.Do(func() { d = a.Send(sym.SelDelegate) })
	if objc.Send[bool](d, objc.RegisterName("respondsToSelector:"), objc.RegisterName("applicationDockMenu:")) {
		t.Fatal("the host's delegate was replaced")
	}
}

func TestWhatNeedsOurClassOrDelegate(t *testing.T) {
	err := app.Require(app.Protocol("CefAppProtocol",
		app.MethodDesc{Sel: "isHandlingSendEvent", Types: "c@:", Required: true}))
	if !errors.Is(err, app.ErrIncompatibleApp) {
		t.Errorf("Require(CefAppProtocol) on a plain NSApplication = %v, want ErrIncompatibleApp", err)
	}
	if err := app.OnSendEvent(func(objc.ID) {}); !errors.Is(err, app.ErrIncompatibleApp) {
		t.Errorf("OnSendEvent = %v, want ErrIncompatibleApp", err)
	}
	if err := app.SetDockMenu(menu.Item{Label: "x"}); !errors.Is(err, app.ErrForeignDelegate) {
		t.Errorf("SetDockMenu = %v, want ErrForeignDelegate", err)
	}
}

func TestOnOpenFallsBackToAppleEvents(t *testing.T) {
	if err := app.OnOpen(func([]*url.URL) {}); err != nil {
		t.Fatal(err)
	}
}

func TestRunRefused(t *testing.T) {
	var err error
	mainthread.Do(func() { err = mainthread.Run(context.Background(), func(context.Context) error { return nil }) })
	if !errors.Is(err, mainthread.ErrLoopOwned) {
		t.Fatalf("Run under a host = %v, want ErrLoopOwned", err)
	}
	if err := mainthread.DoTimeout(func() {}, time.Second); err != nil {
		t.Fatalf("main queue under a host: %v", err)
	}
}
