//go:build darwin

package process

import (
	"errors"
	"testing"
)

func TestPreventAppNap(t *testing.T) {
	end := PreventAppNap("test")
	end()
	end()
}

func TestOtherInstanceNeedsBundle(t *testing.T) {
	if _, err := OtherInstance(); !errors.Is(err, ErrNoBundle) {
		t.Fatalf("OtherInstance = %v, want ErrNoBundle", err)
	}
}
