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

// turn is how long queued functions may run before events get their turn. libdispatch
// serves the main queue until what is there is done, so with one block per
// function a goroutine that keeps queueing keeps out clicks and keys.
const turn = 8 * time.Millisecond

type job struct {
	fn      func()   // nil once the waiter gave up (DoTimeout)
	started bool     // no longer in the queue
	done    chan any // receives the recovered panic value, or nil; nil for Async
}

var (
	trampOnce sync.Once
	tramp     uintptr

	// jobsMu guards what follows and the fields of every job.
	jobsMu sync.Mutex
	queue  []*job               // Do and Async, in the order of the calls
	posted bool                 // the main queue has a block that serves queue
	timed  = map[uintptr]*job{} // After
	nextID uintptr
)

// trampoline is the dispatch_function_t handed to dispatch_async_f and
// dispatch_after_f. One purego callback slot serves every job: the context
// is 0 for queue and a key into timed otherwise, never a Go pointer.
func trampoline() uintptr {
	trampOnce.Do(func() { tramp = purego.NewCallback(runDispatched) })
	return tramp
}

func runDispatched(ctx uintptr) {
	if ctx != 0 {
		jobsMu.Lock()
		j := timed[ctx]
		delete(timed, ctx)
		jobsMu.Unlock()
		run(j.fn, nil)
		return
	}
	for end := time.Now().Add(turn); ; {
		jobsMu.Lock()
		if len(queue) == 0 {
			queue, posted = nil, false
			jobsMu.Unlock()
			return
		}
		j := queue[0]
		queue[0] = nil
		queue = queue[1:]
		j.started = true
		fn := j.fn
		jobsMu.Unlock()
		if fn != nil {
			run(fn, j.done)
		}
		if time.Now().After(end) {
			// posted stays true: this block goes on behind the events.
			sym.DispatchAsyncF(sym.MainQueue, 0, trampoline())
			return
		}
	}
}

func run(fn func(), done chan any) {
	r := RunPooled(fn)
	if done != nil {
		done <- r
	} else if r != nil {
		// Crash as an unrecovered panic would, but on a goroutine of
		// its own rather than through AppKit's frames.
		go panic(r)
	}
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

func enqueue(j *job) {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	queue = append(queue, j)
	if !posted {
		posted = true
		sym.DispatchAsyncF(sym.MainQueue, 0, trampoline())
	}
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
	j := &job{fn: fn, done: make(chan any, 1)}
	enqueue(j)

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
			started := j.started
			if !started {
				j.fn = nil
			}
			jobsMu.Unlock()
			if !started {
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
	enqueue(&job{fn: fn})
}

// After queues fn on the main thread once d has passed (dispatch_after).
// d <= 0 behaves like Async. Panics as Async.
func After(d time.Duration, fn func()) {
	sym.MustBind()
	if d <= 0 {
		Async(fn)
		return
	}
	jobsMu.Lock()
	nextID++
	id := nextID
	timed[id] = &job{fn: fn}
	jobsMu.Unlock()
	sym.DispatchAfterF(sym.DispatchTimeAfter(int64(d)), sym.MainQueue, id, trampoline())
}
