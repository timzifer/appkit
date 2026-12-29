//go:build darwin

package mainthread

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/internal/nsapp"
	akobjc "github.com/timzifer/appkit/objc"
)

// dialog shows an invisible alert and returns the answer. It calls ready when
// the alert is made: AppKit asks the system for its icon, and on a Mac that has
// just started the answer can take longer than all the rest.
func dialog(ready func()) int {
	a := objc.ID(objc.GetClass("NSAlert")).Send(objc.RegisterName("new"))
	w := a.Send(objc.RegisterName("window"))
	w.Send(objc.RegisterName("setAlphaValue:"), float64(0))
	w.Send(objc.RegisterName("setIgnoresMouseEvents:"), true)
	ready()
	return objc.Send[int](a, objc.RegisterName("runModal"))
}

// dialogChild runs in a subprocess: the function of Run returns while a dialog
// is open. A second Run must not be stopped by what is left of the first.
func dialogChild(how string) {
	if how == "again" {
		againChild()
	}
	hangs := func(what string) func() {
		return func() {
			fmt.Println(what)
			out, err := exec.Command("sample", fmt.Sprint(os.Getpid()), "1", "-mayDie").Output()
			stack, _, _ := strings.Cut(string(out), "\n\n    ") // the main thread comes first
			fmt.Println(err, stack[:min(len(stack), 12000)])
			os.Exit(4)
		}
	}
	opened := make(chan struct{}, 4)
	show := func() {
		slow := time.AfterFunc(2*time.Minute, hangs("AppKit does not make the alert"))
		fmt.Println("answer", dialog(func() { slow.Stop(); opened <- struct{}{} }))
	}
	for range 2 {
		var limit *time.Timer
		err := Run(context.Background(), func(context.Context) error {
			switch how {
			case "none":
			case "Do":
				go Do(show)
			case "handler":
				handler(show)
			case "two":
				handler(func() { show(); show() })
			}
			if how != "none" {
				<-opened
			}
			time.Sleep(300 * time.Millisecond)
			fmt.Println("fn returned")
			limit = time.AfterFunc(8*time.Second, hangs("Run does not return"))
			return nil
		})
		limit.Stop()
		if how == "two" {
			<-opened // the second one
		}
		fmt.Println("Run returned:", err)
	}
	os.Exit(0)
}

// againChild calls Run many times. What is left of one must neither stop the
// next too early nor keep it from being stopped.
func againChild() {
	last := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-last:
			case <-time.After(5 * time.Second):
				fmt.Println("Run does not return")
				os.Exit(4)
			}
		}
	}()
	for i, start := 0, time.Now(); time.Since(start) < 3*time.Second; i++ {
		back := false
		err := Run(context.Background(), func(context.Context) error {
			if i%2 == 1 {
				time.Sleep(time.Millisecond)
				if err := DoTimeout(func() {}, 3*time.Second); err != nil {
					return err
				}
			}
			back = true
			return nil
		})
		if err != nil || !back {
			fmt.Println("Run", i, "returned", err, "fn is back:", back)
			os.Exit(5)
		}
		last <- struct{}{}
	}
	os.Exit(0)
}

func TestRunAfterRun(t *testing.T) {
	for i := range 4 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), "APPKIT_TEST_DIALOG=again")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%v, output:\n%s", err, out)
			}
		})
	}
}

var handlers int

// handler calls f on the main thread as AppKit does, not from the main queue.
func handler(f func()) {
	handlers++
	sel := objc.RegisterName("goAppKitTest")
	cls, err := akobjc.RegisterClass(akobjc.ClassDef{
		Name:    fmt.Sprint("GoAppKitTestHandler", handlers),
		Super:   objc.GetClass("NSObject"),
		Methods: []objc.MethodDef{{Cmd: sel, Fn: func(objc.ID, objc.SEL) { f() }}},
	})
	if err != nil {
		panic(err)
	}
	nsapp.PerformOnMain(objc.ID(cls).Send(objc.RegisterName("new")), sel, 0)
}

func TestRunReturnsUnderDialog(t *testing.T) {
	const stopped = "answer -1000\n" // NSModalResponseStop
	for how, answers := range map[string]string{"none": "", "handler": stopped, "Do": stopped, "two": stopped + stopped} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^$")
			cmd.Env = append(os.Environ(), "APPKIT_TEST_DIALOG="+how)
			out, err := cmd.CombinedOutput()
			round := "fn returned\n" + answers + "Run returned: <nil>\n"
			if err != nil || string(out) != round+round {
				t.Errorf("%v, output:\n%s", err, out)
			}
		})
	}
}
