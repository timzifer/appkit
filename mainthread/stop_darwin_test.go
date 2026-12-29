//go:build darwin

package mainthread

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/internal/nsapp"
	akobjc "github.com/timzifer/appkit/objc"
)

// dialog shows an invisible alert and returns the answer.
func dialog() int {
	a := objc.ID(objc.GetClass("NSAlert")).Send(objc.RegisterName("new"))
	w := a.Send(objc.RegisterName("window"))
	w.Send(objc.RegisterName("setAlphaValue:"), float64(0))
	w.Send(objc.RegisterName("setIgnoresMouseEvents:"), true)
	return objc.Send[int](a, objc.RegisterName("runModal"))
}

// dialogChild runs in a subprocess: the function of Run returns while a dialog
// is open. A second Run must not be stopped by what is left of the first.
func dialogChild(how string) {
	start := time.Now()
	var opened atomic.Int64 // when the last dialog was asked for
	time.AfterFunc(8*time.Second, func() {
		fmt.Println("Run does not return, last dialog after", time.Duration(opened.Load()))
		out, err := exec.Command("sample", fmt.Sprint(os.Getpid()), "1", "-mayDie").Output()
		stack, _, _ := strings.Cut(string(out), "\n\n    ") // the main thread comes first
		fmt.Println(err, stack[:min(len(stack), 12000)])
		os.Exit(4)
	})
	show := func() {
		opened.Store(int64(time.Since(start)))
		fmt.Println("answer", dialog())
	}
	for range 2 {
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
			time.Sleep(300 * time.Millisecond)
			fmt.Println("fn returned")
			return nil
		})
		fmt.Println("Run returned:", err)
	}
	os.Exit(0)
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
