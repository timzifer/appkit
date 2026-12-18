//go:build darwin

package workspace

import (
	"errors"
	"net/url"
	"testing"
)

func TestOpenUnknownScheme(t *testing.T) {
	u, _ := url.Parse("x-appkit-test-no-such-scheme://nothing")
	if err := Open(u); !errors.Is(err, ErrNotOpened) {
		t.Fatalf("Open = %v, want ErrNotOpened", err)
	}
	if err := Reveal(); err != nil {
		t.Fatal(err)
	}
}
