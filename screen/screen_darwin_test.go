//go:build darwin

package screen

import (
	"context"
	"os"
	"runtime"
	"testing"

	"github.com/timzifer/appkit/mainthread"
)

func init() { runtime.LockOSThread() }

func TestMain(m *testing.M) {
	code := 1
	_ = mainthread.Run(context.Background(), func(context.Context) error {
		code = m.Run()
		return nil
	})
	os.Exit(code)
}

func TestAll(t *testing.T) {
	all := All()
	if len(all) == 0 {
		t.Skip("no screens (headless)")
	}
	p := all[0]
	if !p.Primary || p.Frame.X != 0 || p.Frame.Y != 0 || p.Scale < 1 || p.ID == 0 {
		t.Fatalf("primary screen = %+v", p)
	}
	if PrimaryHeight() != p.Frame.Height {
		t.Fatalf("PrimaryHeight = %v, frame %v", PrimaryHeight(), p.Frame)
	}
	if r := FromAppKit(0, 0, 10, 10); r.Y != p.Frame.Height-10 {
		t.Fatalf("FromAppKit = %+v", r)
	}
	_ = MouseLocation()
}
