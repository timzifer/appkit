//go:build darwin

package unotify

import "testing"

// TestBind checks symbols.txt against the UserNotifications framework of the
// machine running the test. It needs neither a bundle nor a window server.
func TestBind(t *testing.T) {
	if err := Bind(); err != nil {
		t.Fatal(err)
	}
}
