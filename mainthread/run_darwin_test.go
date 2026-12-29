//go:build darwin

package mainthread

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
)

func init() { runtime.LockOSThread() }

// TestMain drives the main loop with Run, so the tests below run in Owned
// mode with a real [NSApp run] on the main thread.
func TestMain(m *testing.M) {
	if how := os.Getenv("APPKIT_TEST_DIALOG"); how != "" {
		dialogChild(how)
	}
	code := 1
	err := Run(context.Background(), func(context.Context) error {
		code = m.Run()
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "Run:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func TestModeOwned(t *testing.T) {
	if m := Mode(); m != Owned {
		t.Fatalf("Mode = %v, want owned", m)
	}
	if o := Owner(); o == "" {
		t.Fatal("Owner is empty")
	}
}

func TestDoRunsOnMainThread(t *testing.T) {
	if IsMainThread() {
		t.Fatal("test goroutine on the main thread")
	}
	var onMain bool
	Do(func() { onMain = IsMainThread() })
	if !onMain {
		t.Fatal("Do did not run on the main thread")
	}
}

func TestDoRepanics(t *testing.T) {
	defer func() {
		if r := recover(); r != "boom" {
			t.Fatalf("recovered %v, want boom", r)
		}
	}()
	Do(func() { panic("boom") })
}

func TestAfter(t *testing.T) {
	start := time.Now()
	done := make(chan time.Duration, 1)
	After(50*time.Millisecond, func() { done <- time.Since(start) })
	select {
	case d := <-done:
		if d < 45*time.Millisecond {
			t.Fatalf("After ran after %v", d)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("After never ran")
	}
}

func TestSecondRunIsRefused(t *testing.T) {
	if err := Run(context.Background(), nil); !errors.Is(err, ErrNotMainThread) {
		t.Fatalf("Run off the main thread = %v, want ErrNotMainThread", err)
	}
	var runErr, pumpErr error
	Do(func() {
		runErr = Run(context.Background(), func(context.Context) error { return nil })
		pumpErr = ExternalPump()
	})
	for name, err := range map[string]error{"Run": runErr, "ExternalPump": pumpErr} {
		var owned *OwnedError
		if !errors.Is(err, ErrLoopOwned) || !errors.As(err, &owned) || owned.Mode != Owned {
			t.Errorf("second %s = %v, want ErrLoopOwned by the owner", name, err)
		}
	}
}
