//go:build darwin

package mainthread

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ebitengine/purego/objc"

	"github.com/timzifer/appkit/internal/dispatch"
	"github.com/timzifer/appkit/internal/nsapp"
	"github.com/timzifer/appkit/internal/sym"
)

// TestOrder: functions run in the order of the calls of one goroutine, and a
// Do does not overtake the Asyncs before it.
func TestOrder(t *testing.T) {
	const goroutines, calls = 10, 1000
	var got [goroutines][]int // main thread only
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Go(func() {
			for i := range calls {
				if i%100 == 99 {
					Do(func() { got[g] = append(got[g], i) })
				} else {
					Async(func() { got[g] = append(got[g], i) })
				}
			}
		})
	}
	wg.Wait() // the last call of each is a Do
	for g := range got {
		if len(got[g]) != calls {
			t.Errorf("goroutine %d: %d of %d functions ran", g, len(got[g]), calls)
			continue
		}
		for i, n := range got[g] {
			if n != i {
				t.Errorf("goroutine %d: call %d ran in place %d", g, n, i)
				break
			}
		}
	}
}

// TestAsyncOnMainThread: it does not run fn at once there either.
func TestAsyncOnMainThread(t *testing.T) {
	ran := make(chan bool, 1)
	Do(func() {
		returned := false
		Async(func() { ran <- returned })
		returned = true
	})
	select {
	case after := <-ran:
		if !after {
			t.Error("fn ran before the caller had returned")
		}
	case <-time.After(2 * time.Second):
		t.Error("fn never ran")
	}
}

// TestTimeoutDropsOnlyItsOwn: what is queued around a Do that gave up runs.
func TestTimeoutDropsOnlyItsOwn(t *testing.T) {
	release := make(chan struct{})
	var ran []string // main thread only
	Async(func() { <-release })
	Async(func() { ran = append(ran, "before") })
	err := DoTimeout(func() { ran = append(ran, "dropped") }, 20*time.Millisecond)
	Async(func() { ran = append(ran, "after") })
	close(release)
	if !errors.Is(err, dispatch.ErrTimeout) {
		t.Errorf("DoTimeout = %v", err)
	}
	Do(func() {
		if len(ran) != 2 || ran[0] != "before" || ran[1] != "after" {
			t.Errorf("ran %v", ran)
		}
	})
}

// TestEventsDuringAsync: a goroutine that calls Async without pause does not
// keep events waiting.
func TestEventsDuringAsync(t *testing.T) {
	const subtype = 4711
	var events []objc.ID
	var app objc.ID
	seen := make(chan time.Time, 1)
	Do(func() {
		app = nsapp.Current()
		for range 6 {
			ev := objc.ID(sym.ClsNSEvent).Send(
				sym.SelOtherEventWithTypeLocationModifierFlagsTimestampWindowNumberContextSubtypeData1Data2,
				uint(nsEventTypeApplicationDefined), sym.Point{}, uint(0), float64(0), 0, objc.ID(0), int16(subtype), 0, 0)
			events = append(events, ev.Send(objc.RegisterName("retain")))
		}
	})
	var flooding atomic.Bool
	if err := nsapp.OnSendEvent(func(ev objc.ID) {
		if flooding.Load() && objc.Send[uint](ev, objc.RegisterName("type")) == nsEventTypeApplicationDefined &&
			objc.Send[int16](ev, objc.RegisterName("subtype")) == subtype {
			seen <- time.Now()
		}
	}); err != nil {
		t.Fatal(err)
	}

	flooding.Store(true)
	var waiting atomic.Int64
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for flooding.Load() {
			if waiting.Load() > 20000 {
				time.Sleep(100 * time.Microsecond)
				continue
			}
			waiting.Add(1)
			Async(func() {
				waiting.Add(-1)
				for end := time.Now().Add(200 * time.Microsecond); flooding.Load() && time.Now().Before(end); {
				}
			})
		}
	}()
	time.Sleep(200 * time.Millisecond)
	var worst time.Duration
	for i, ev := range events {
		start := time.Now()
		app.Send(sym.SelPostEventAtStart, ev, false)
		select {
		case at := <-seen:
			worst = max(worst, at.Sub(start))
		case <-time.After(time.Second):
			t.Errorf("event %d did not arrive within a second", i)
		}
		if t.Failed() {
			break
		}
	}
	flooding.Store(false)
	<-stopped
	Do(func() {})
	t.Logf("slowest event: %v", worst)
	limit := 100 * time.Millisecond
	if runtime.GOARCH == "amd64" {
		limit = 500 * time.Millisecond // the Intel runners of GitHub needed up to 279 ms
	}
	if worst > limit {
		t.Errorf("an event took %v", worst)
	}
}
