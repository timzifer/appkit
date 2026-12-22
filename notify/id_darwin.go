//go:build darwin

package notify

import (
	"crypto/rand"
	"encoding/hex"
)

// newID returns a random notification ID.
func newID() string {
	var b [12]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	return "n-" + hex.EncodeToString(b[:])
}
