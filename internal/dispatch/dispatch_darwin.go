//go:build darwin

// Package dispatch brings work onto the main thread through the main
// dispatch queue. It works the same whoever drives the main run loop
// (mainthread.Run, a host's [NSApp run], or mainthread.Drain), which is why
// every other package uses it instead of knowing who pumps.
package dispatch

import (
	"errors"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/internal/sym"
)

// ErrTimeout is returned by DoTimeout when the main queue did not run the
// function in time: nobody is running the main run loop.
var ErrTimeout = errors.New("appkit: main run loop did not respond")

type job struct {
	fn   func()
	done chan any // receives the recovered panic value, or nil; nil for Async
}

var (
	trampOnce sync.Once
	tramp     uintptr

	jobsMu sync.Mutex
	jobs   = map[uintptr]*job{}
	nextID uintptr
)

// trampoline is the dispatch_function_t handed to dispatch_async_f and
// dispatch_after_f. One purego callback slot serves every job: the context
// is a key into jobs, never a Go pointer.
func trampoline() uintptr {
	trampOnce.Do(func() { tramp = purego.NewCallback(runDispatched) })
	return tramp
}

func runDispatched(ctx uintptr) {
	jobsMu.Lock()
	j := jobs[ctx]
	delete(jobs, ctx)
	jobsMu.Unlock()
	if j == nil {
		return // the waiter gave up (DoTimeout)
	}
	r := RunPooled(j.fn)
	if j.done == nil {
		if r != nil {
			// Crash as an unrecovered panic would, but on a goroutine of
			// its own rather than through AppKit's frames.
			go panic(r)
		}
		return
	}
	j.done <- r
}

// RunPooled runs fn inside an autorelease pool and returns what it panicked
// with, if anything. A panic must not unwind through Objective-C frames.
func RunPooled(fn func()) (recovered any) {
	pool := objc.ID(sym.ClsNSAutoreleasePool).Send(sym.SelAlloc).Send(sym.SelInit)
	defer pool.Send(sym.SelDrain)
	defer func() { recovered = recover() }()
	fn()
	return nil
}

func enqueue(fn func(), wait bool) (uintptr, *job) {
	j := &job{fn: fn}
	if wait {
		j.done = make(chan any, 1)
	}
	jobsMu.Lock()
	nextID++
	id := nextID
	jobs[id] = j
	jobsMu.Unlock()
	return id, j
}

// IsMainThread reports whether the caller runs on the process main thread.
func IsMainThread() bool {
	sym.MustBind()
	return sym.PthreadMainNP() != 0
}

// Do runs fn on the main thread and waits for it. On the main thread it runs
// fn inline. A panic in fn is re-raised in the caller.
func Do(fn func()) {
	if err := do(fn, 0); err != nil {
		panic(err) // unreachable without a timeout
	}
}

// DoTimeout is Do with an upper bound on how long to wait for the main queue
// to pick fn up. On timeout fn is dropped and will not run later.
func DoTimeout(fn func(), timeout time.Duration) error { return do(fn, timeout) }

func do(fn func(), timeout time.Duration) error {
	sym.MustBind()
	if IsMainThread() {
		if r := RunPooled(fn); r != nil {
			panic(r)
		}
		return nil
	}
	id, j := enqueue(fn, true)
	sym.DispatchAsyncF(sym.MainQueue, id, trampoline())

	var r any
	if timeout <= 0 {
		r = <-j.done
	} else {
		t := time.NewTimer(timeout)
		defer t.Stop()
		select {
		case r = <-j.done:
		case <-t.C:
			jobsMu.Lock()
			_, queued := jobs[id]
			delete(jobs, id)
			jobsMu.Unlock()
			if queued {
				return ErrTimeout // never started, and now never will
			}
			r = <-j.done // already running: wait it out
		}
	}
	if r != nil {
		panic(r)
	}
	return nil
}

// Async queues fn on the main thread without waiting, also when called on
// the main thread. A panic in fn crashes the program from another
// goroutine, as an unrecovered panic would, instead of unwinding through
// AppKit.
func Async(fn func()) {
	sym.MustBind()
	id, _ := enqueue(fn, false)
	sym.DispatchAsyncF(sym.MainQueue, id, trampoline())
}

// After queues fn on the main thread once d has passed (dispatch_after).
// d <= 0 behaves like Async. Panics as Async.
func After(d time.Duration, fn func()) {
	sym.MustBind()
	if d <= 0 {
		Async(fn)
		return
	}
	id, _ := enqueue(fn, false)
	sym.DispatchAfterF(sym.DispatchTimeAfter(int64(d)), sym.MainQueue, id, trampoline())
}
