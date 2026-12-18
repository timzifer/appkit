//go:build darwin

// Package externaltest runs the External mode: the test's main goroutine
// pumps with Drain, as gomium's select loop does. It is a package of its own
// because a process can only enter one mode.
package externaltest

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/app"
	"github.com/timzifer/appkit/mainthread"
	akobjc "github.com/timzifer/appkit/objc"
)

func init() { runtime.LockOSThread() }

var (
	// What TestMain found on the main thread before the tests ran.
	foreignClaimErr      error
	eventsServeMainQueue bool
)

// markerKey mirrors internal/loop: the key every copy of the library uses.
const markerKey = "github.com/timzifer/appkit/loop.owner"

func TestMain(m *testing.M) {
	nsApp, err := app.Install(app.Options{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Install:", err)
		os.Exit(1)
	}
	ns := objc.ID(nsApp)

	// A second copy of the library (another major version) claimed the loop
	// before us: it left its marker on NSApp, which our Go state knows
	// nothing about.
	akobjc.SetAssociated(ns, markerKey, akobjc.NSString("1|github.com/timzifer/appkit/v2@v2.0.0 mainthread.Run"), akobjc.AssociateRetain)
	foreignClaimErr = mainthread.ExternalPump()
	akobjc.SetAssociated(ns, markerKey, 0, akobjc.AssociateRetain)

	// Open question 2: does dequeuing events alone serve the main queue?
	eventsServeMainQueue = probeEventsServeMainQueue()

	if err := mainthread.ExternalPump(); err != nil {
		fmt.Fprintln(os.Stderr, "ExternalPump:", err)
		os.Exit(1)
	}
	result := make(chan int, 1)
	go func() { result <- m.Run() }()
	for {
		select {
		case code := <-result:
			os.Exit(code)
		case <-time.After(time.Millisecond):
			mainthread.Drain(0)
		}
	}
}

func probeEventsServeMainQueue() bool {
	var ran atomic.Bool
	queued := make(chan struct{})
	go func() {
		mainthread.Async(func() { ran.Store(true) })
		close(queued)
	}()
	<-queued
	deadline := time.Now().Add(200 * time.Millisecond)
	for !ran.Load() && time.Now().Before(deadline) {
		drainEventsOnly()
	}
	return ran.Load()
}

func TestSecondCopyClaimIsSeen(t *testing.T) {
	var owned *mainthread.OwnedError
	if !errors.As(foreignClaimErr, &owned) {
		t.Fatalf("ExternalPump with a foreign marker = %v, want *OwnedError", foreignClaimErr)
	}
	if owned.Mode != mainthread.Owned || owned.Owner != "github.com/timzifer/appkit/v2@v2.0.0 mainthread.Run" {
		t.Fatalf("OwnedError = %+v", owned)
	}
}

func TestModeExternal(t *testing.T) {
	if m := mainthread.Mode(); m != mainthread.External {
		t.Fatalf("Mode = %v, want external", m)
	}
}

func TestDrainServesMainQueue(t *testing.T) {
	t.Logf("open question 2: nextEventMatchingMask: alone serves the main queue: %v", eventsServeMainQueue)
	done := make(chan struct{})
	mainthread.Async(func() { close(done) })
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Drain did not run the main queue")
	}
	if err := mainthread.DoTimeout(func() {}, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestRunRefusedInExternal(t *testing.T) {
	var err error
	mainthread.Do(func() { err = mainthread.ExternalPump() })
	if !errors.Is(err, mainthread.ErrLoopOwned) {
		t.Fatalf("second ExternalPump = %v, want ErrLoopOwned", err)
	}
}
