//go:build darwin

package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/mainthread"
	"github.com/timzifer/appkit/menu"
	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

func init() { runtime.LockOSThread() }

// cefMethods is CefAppProtocol as include/cef_application_mac.h declares it.
var cefMethods = []MethodDesc{
	{Sel: "isHandlingSendEvent", Types: "c@:", Required: true},
	{Sel: "setHandlingSendEvent:", Types: "v@:c", Required: true},
}

func TestMain(m *testing.M) {
	if os.Getenv("APPKIT_TEST_ASK") != "" {
		askChild(os.Getenv("APPKIT_TEST_ASK"))
		return
	}
	if os.Getenv("APPKIT_TEST_QUIT") != "" {
		quitChild()
		return
	}
	// Before anything installs NSApp, as gomium would.
	if err := Require(Protocol("CefAppProtocol", cefMethods...)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := 1
	if err := mainthread.Run(context.Background(), func(context.Context) error {
		code = m.Run()
		return nil
	}); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func nsApp(t *testing.T) objc.ID {
	t.Helper()
	a, err := Install(Options{})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCefAppProtocol(t *testing.T) {
	a := nsApp(t)
	var conforms, handlingOutside bool
	mainthread.Do(func() {
		p := objc.GetProtocol("CefAppProtocol")
		conforms = objc.Send[bool](a, sym.SelConformsToProtocol, p)
		handlingOutside = objc.Send[bool](a, objc.RegisterName("isHandlingSendEvent"))
	})
	if !conforms {
		t.Fatal("NSApp does not conform to CefAppProtocol")
	}
	if handlingOutside {
		t.Fatal("isHandlingSendEvent outside sendEvent:")
	}
}

func TestOnSendEventSeesHandlingFlag(t *testing.T) {
	a := nsApp(t)
	seen := make(chan bool, 16)
	if err := OnSendEvent(func(objc.ID) {
		select {
		case seen <- objc.Send[bool](a, objc.RegisterName("isHandlingSendEvent")):
		default:
		}
	}); err != nil {
		t.Fatal(err)
	}
	mainthread.Do(func() {
		ev := objc.ID(sym.ClsNSEvent).Send(
			sym.SelOtherEventWithTypeLocationModifierFlagsTimestampWindowNumberContextSubtypeData1Data2,
			uint(15), sym.Point{}, uint(0), float64(0), 0, objc.ID(0), int16(0), 0, 0)
		a.Send(sym.SelPostEventAtStart, ev, false)
	})
	select {
	case v := <-seen:
		if !v {
			t.Fatal("isHandlingSendEvent false inside sendEvent:")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("hook never ran")
	}
}

func TestLateRequire(t *testing.T) {
	nsApp(t)
	// Adopting a protocol whose methods the class has: added on the fly.
	if err := Require(Protocol("GoAppKitTestProtocol", MethodDesc{Sel: "isHandlingSendEvent", Types: "c@:", Required: true})); err != nil {
		t.Fatalf("late Require of a satisfiable protocol: %v", err)
	}
	// A protocol with a method nobody implements cannot be met.
	err := Require(Protocol("GoAppKitMissingProtocol", MethodDesc{Sel: "fooBar", Types: "v@:", Required: true}))
	var inc *IncompatibleError
	if !errors.Is(err, ErrIncompatibleApp) || !errors.As(err, &inc) || !strings.Contains(inc.Missing, "GoAppKitMissingProtocol") {
		t.Fatalf("Require of an unmet protocol = %v", err)
	}
	// A method with an implementation is added.
	if err := Require(Method("goAppKitAnswer", "q@:", func(objc.ID, objc.SEL) int { return 42 })); err != nil {
		t.Fatal(err)
	}
	var got int
	mainthread.Do(func() { got = objc.Send[int](nsApp(t), objc.RegisterName("goAppKitAnswer")) })
	if got != 42 {
		t.Fatalf("goAppKitAnswer = %d", got)
	}
}

func TestOnOpenColdStartBuffer(t *testing.T) {
	a := nsApp(t)
	// The launch delivers a document before any handler exists.
	mainthread.Do(func() {
		arr := objc.ID(sym.ClsNSMutableArray).Send(sym.SelArray)
		arr.Send(sym.SelAddObject, objc.ID(sym.ClsNSURL).Send(sym.SelURLWithString, akobjc.NSString("myapp://callback?code=1")))
		a.Send(sym.SelDelegate).Send(objc.RegisterName("application:openURLs:"), a, arr)
	})
	got := make(chan []*url.URL, 1)
	if err := OnOpen(func(urls []*url.URL) { got <- urls }); err != nil {
		t.Fatal(err)
	}
	select {
	case urls := <-got:
		if len(urls) != 1 || urls[0].String() != "myapp://callback?code=1" {
			t.Fatalf("OnOpen got %v", urls)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("buffered URL never delivered")
	}
}

func TestDockMenuThroughDelegate(t *testing.T) {
	a := nsApp(t)
	if err := SetDockMenu(menu.Item{Label: "New Window"}); err != nil {
		t.Fatal(err)
	}
	var m objc.ID
	sel := objc.RegisterName("applicationDockMenu:")
	mainthread.Do(func() { m = a.Send(sym.SelDelegate).Send(sel, a) })
	if m == 0 {
		t.Fatal("applicationDockMenu: returned nil")
	}
	if err := SetDockMenu(); err != nil {
		t.Fatal(err)
	}
	mainthread.Do(func() { m = a.Send(sym.SelDelegate).Send(sel, a) })
	if m != 0 {
		t.Fatal("dock menu not removed")
	}
}

func TestMenusAndDock(t *testing.T) {
	if err := InstallDefaultMenu("Test"); err != nil {
		t.Fatal(err)
	}
	if err := Dock().SetBadge("3"); err != nil {
		t.Fatal(err)
	}
	if err := Dock().SetBadge(""); err != nil {
		t.Fatal(err)
	}
	p, err := ActivationPolicy()
	if err != nil || p == PolicyUnchanged {
		t.Fatalf("ActivationPolicy = %v, %v", p, err)
	}
}

// quitChild runs in a subprocess: it asks the application to quit while
// Run's fn is busy and reports what fn saw.
func quitChild() {
	err := mainthread.Run(context.Background(), func(ctx context.Context) error {
		time.AfterFunc(100*time.Millisecond, func() {
			mainthread.Async(func() {
				a, _ := Install(Options{})
				a.Send(objc.RegisterName("terminate:"), objc.ID(0))
			})
		})
		<-ctx.Done()
		fmt.Println("cause:", context.Cause(ctx))
		time.Sleep(50 * time.Millisecond) // cleanup takes a while; the process must wait
		fmt.Println("fn returned")
		if os.Getenv("APPKIT_TEST_QUIT") == "fail" {
			return errors.New("cleanup failed")
		}
		return nil
	})
	fmt.Println("Run returned:", err) // must not happen: AppKit exits
	os.Exit(3)
}

func TestQuitEndsContextAndWaitsForFn(t *testing.T) {
	for mode, wantCode := range map[string]int{"ok": 0, "fail": 1} {
		cmd := exec.Command(os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "APPKIT_TEST_QUIT="+mode)
		out, err := cmd.Output()
		code := 0
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		s := string(out)
		if !strings.Contains(s, "cause: "+mainthread.ErrTerminated.Error()) || !strings.Contains(s, "fn returned") || strings.Contains(s, "Run returned") {
			t.Errorf("%s: output %q", mode, s)
		}
		if code != wantCode {
			t.Errorf("%s: exit code %d, want %d", mode, code, wantCode)
		}
	}
}

// askChild runs in a subprocess with a handler of OnQuit.
func askChild(mode string) {
	err := mainthread.Run(context.Background(), func(ctx context.Context) error {
		a, err := Install(Options{})
		if err != nil {
			return err
		}
		// As Cmd-Q, not from inside the main queue.
		quit := func() {
			a.Send(objc.RegisterName("performSelectorOnMainThread:withObject:waitUntilDone:"), objc.RegisterName("terminate:"), objc.ID(0), false)
		}
		var n atomic.Int32
		asked := make(chan struct{}, 10)
		stop := make(chan struct{})
		if err := OnQuit(func() bool {
			asked <- struct{}{}
			i := n.Add(1)
			if i == 1 {
				if mainthread.IsMainThread() {
					fmt.Println("asked on the main thread")
				}
				quit() // is ignored while the question is open
				for range 20 {
					if err := mainthread.DoTimeout(func() {}, 2*time.Second); err != nil {
						fmt.Println("Do:", err)
						os.Exit(4)
					}
					time.Sleep(5 * time.Millisecond)
				}
				if mode == "return" {
					close(stop)
					select {} // the user never answers
				}
			}
			fmt.Println("question", i)
			return i == 2
		}); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond) // let AppKit finish launching
		quit()
		<-asked
		if mode == "return" {
			<-stop
			fmt.Println("fn returned")
			return nil
		}
		time.Sleep(300 * time.Millisecond)
		if ctx.Err() != nil {
			fmt.Println("no was taken for yes")
		}
		quit()
		<-ctx.Done()
		fmt.Println("cause:", context.Cause(ctx))
		return nil
	})
	fmt.Println("Run returned:", err) // must not happen: AppKit exits
	os.Exit(3)
}

// TestOnQuit: the first answer is no, the second yes. In the other mode fn
// returns while the question is open.
func TestOnQuit(t *testing.T) {
	for mode, want := range map[string]string{
		"answer": "question 1\nquestion 2\ncause: " + mainthread.ErrTerminated.Error() + "\n",
		"return": "fn returned\n",
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
		cmd.Env = append(os.Environ(), "APPKIT_TEST_ASK="+mode)
		out, err := cmd.Output()
		cancel()
		if err != nil || string(out) != want {
			t.Errorf("%s: %v, output %q, want %q", mode, err, out, want)
		}
	}
}

func TestCurrentIsInstalledApp(t *testing.T) {
	a := nsApp(t)
	if got := Current(); got != a {
		t.Fatalf("Current = %#x, want NSApp %#x", got, a)
	}
}
