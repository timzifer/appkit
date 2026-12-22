//go:build darwin

package intents

import "testing"

// TestBind checks symbols.txt against the Intents framework of the machine
// running the test. It needs neither a bundle nor a window server.
func TestBind(t *testing.T) {
	if err := Bind(); err != nil {
		t.Fatal(err)
	}
}
