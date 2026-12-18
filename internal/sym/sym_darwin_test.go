//go:build darwin

package sym

import "testing"

// TestBind checks symbols.txt against the AppKit of the machine running the
// test. It needs no window server.
func TestBind(t *testing.T) {
	if err := Bind(); err != nil {
		t.Fatal(err)
	}
	for _, c := range symbols.Classes {
		if *c.Ptr == 0 {
			t.Errorf("class %s unresolved", c.Name)
		}
	}
	if MainQueue == 0 || DefaultRunLoopMode == 0 {
		t.Fatal("main queue or default run loop mode unresolved")
	}
}
