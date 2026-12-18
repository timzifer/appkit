//go:build darwin

package menu

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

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

func TestClickRunsHandlerOffMainThread(t *testing.T) {
	clicked := make(chan bool, 1)
	m, err := New([]Item{
		{Label: "Info", Disabled: true},
		Separator(),
		{Label: "Sub", Submenu: []Item{{Label: "Inner"}}},
		{Label: "Go", Key: "g", OnClick: func() { clicked <- mainthread.IsMainThread() }},
		{Label: "Copy", Action: "copy:"},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release()

	var n int
	var sub objc.ID
	mainthread.Do(func() {
		n = objc.Send[int](m.ID(), sym.SelNumberOfItems)
		sub = m.ID().Send(sym.SelItemAtIndex, 2).Send(sym.SelSubmenu)
		m.ID().Send(sym.SelPerformActionForItemAtIndex, 3)
	})
	if n != 5 {
		t.Fatalf("%d items, want 5", n)
	}
	if sub == 0 {
		t.Fatal("submenu missing")
	}
	select {
	case onMain := <-clicked:
		if onMain {
			t.Fatal("OnClick ran on the main thread")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnClick never ran")
	}
}

func TestCustomDispatch(t *testing.T) {
	var queued []func()
	m, err := New([]Item{{Label: "A", OnClick: func() {}}}, Options{Dispatch: func(fn func()) { queued = append(queued, fn) }})
	if err != nil {
		t.Fatal(err)
	}
	mainthread.Do(func() { m.ID().Send(sym.SelPerformActionForItemAtIndex, 0) })
	m.Release()
	m.Release()
	if len(queued) != 1 {
		t.Fatalf("%d callbacks dispatched, want 1", len(queued))
	}
}
