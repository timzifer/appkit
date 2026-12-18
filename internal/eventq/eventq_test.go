package eventq

import (
	"sync"
	"testing"
	"time"
)

func TestEventQueueOrderAndClose(t *testing.T) {
	q := New()
	var mu sync.Mutex
	var got []int
	for i := range 100 {
		q.Push(func() {
			mu.Lock()
			got = append(got, i)
			mu.Unlock()
		})
	}
	q.Close()
	select {
	case <-q.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("queue did not drain after close")
	}
	if len(got) != 100 {
		t.Fatalf("ran %d callbacks, want 100", len(got))
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("callback %d ran as #%d", v, i)
		}
	}
	q.Push(func() { t.Error("callback ran after close") })
}

func TestEventQueueCloseFromCallback(t *testing.T) {
	q := New()
	q.Push(q.Close)
	select {
	case <-q.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("close from a callback deadlocked")
	}
}
