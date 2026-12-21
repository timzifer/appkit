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

	akobjc "github.com/timzifer/appkit/objc"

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

// title returns the title of the item at path (indexes into nested menus).
func title(m *Menu, path ...int) string {
	var s string
	mainthread.Do(func() {
		menu := m.ID()
		var mi objc.ID
		for i, idx := range path {
			mi = menu.Send(sym.SelItemAtIndex, idx)
			if i < len(path)-1 {
				menu = mi.Send(sym.SelSubmenu)
			}
		}
		s = akobjc.GoString(mi.Send(objc.RegisterName("title")))
	})
	return s
}

func count(m *Menu) int {
	var n int
	mainthread.Do(func() { n = objc.Send[int](m.ID(), sym.SelNumberOfItems) })
	return n
}

// openMenu and closeMenu send what AppKit sends the delegate.
func openMenu(m *Menu) {
	mainthread.Do(func() { m.target.Send(objc.RegisterName("menuWillOpen:"), m.ID()) })
}

func closeMenu(m *Menu) {
	mainthread.Do(func() { m.target.Send(objc.RegisterName("menuDidClose:"), m.ID()) })
}

// settle waits until the main queue has run what was queued before.
func settle() { mainthread.Do(func() {}); mainthread.Do(func() {}) }

func TestUpdateInPlace(t *testing.T) {
	var got []string
	m, err := New([]Item{
		{Label: "A", OnClick: func() { got = append(got, "old") }},
		Separator(),
		{Label: "Sub", Submenu: []Item{{Label: "Inner"}}},
	}, Options{Dispatch: func(fn func()) { fn() }})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release()
	ns := m.ID()
	openMenu(m)
	m.Update([]Item{
		{Label: "B", Checked: true, OnClick: func() { got = append(got, "new") }},
		Separator(),
		{Label: "Sub2", Submenu: []Item{{Label: "Inner2", Disabled: true}}},
	})
	if m.ID() != ns {
		t.Fatal("Update replaced the NSMenu")
	}
	if s := title(m, 0); s != "B" {
		t.Fatalf("title %q, want B", s)
	}
	if s := title(m, 2, 0); s != "Inner2" {
		t.Fatalf("submenu title %q, want Inner2", s)
	}
	mainthread.Do(func() { m.ID().Send(sym.SelPerformActionForItemAtIndex, 0) })
	if len(got) != 1 || got[0] != "new" {
		t.Fatalf("clicks %v, want [new]", got)
	}
	if !m.IsOpen() {
		t.Fatal("IsOpen false while open")
	}
	closeMenu(m)
	settle()
	if m.IsOpen() {
		t.Fatal("IsOpen true after close")
	}
}

func TestUpdateStructureWaitsForClose(t *testing.T) {
	var log []string
	m, err := New([]Item{{Label: "A", OnClick: func() { log = append(log, "A") }}}, Options{
		Dispatch:   func(fn func()) { fn() },
		OnDidClose: func() { log = append(log, "closed") },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Release()

	// Closed: applied at once.
	m.Update([]Item{{Label: "A", OnClick: func() { log = append(log, "A") }}, {Label: "B"}})
	if n := count(m); n != 2 {
		t.Fatalf("%d items, want 2", n)
	}

	// Open: pending until closed; the closing click still runs.
	openMenu(m)
	m.Update([]Item{{Label: "X"}, Separator(), {Label: "Y"}})
	if n := count(m); n != 2 {
		t.Fatalf("%d items while open, want 2", n)
	}
	mainthread.Do(func() {
		m.target.Send(objc.RegisterName("menuDidClose:"), m.ID())
		m.ID().Send(sym.SelPerformActionForItemAtIndex, 0) // action after menuDidClose:
	})
	settle()
	if n := count(m); n != 3 {
		t.Fatalf("%d items after close, want 3", n)
	}
	if s := title(m, 2); s != "Y" {
		t.Fatalf("title %q, want Y", s)
	}
	if len(log) != 2 || log[0] != "A" || log[1] != "closed" {
		t.Fatalf("log %v, want [A closed]", log)
	}
}

func TestReleaseWhileOpen(t *testing.T) {
	var log []string
	m, err := New([]Item{{Label: "A", OnClick: func() { log = append(log, "A") }}}, Options{
		Dispatch: func(fn func()) { fn() },
	})
	if err != nil {
		t.Fatal(err)
	}
	openMenu(m)
	m.Release()
	if m.ID() == 0 {
		t.Fatal("open menu freed before it closed")
	}
	mainthread.Do(func() {
		m.target.Send(objc.RegisterName("menuDidClose:"), m.ID())
		m.ID().Send(sym.SelPerformActionForItemAtIndex, 0)
	})
	settle()
	if len(log) != 1 {
		t.Fatalf("log %v, want [A]", log)
	}
	if m.ID() != 0 {
		t.Fatal("menu not freed after close")
	}
	m.Release()
}
