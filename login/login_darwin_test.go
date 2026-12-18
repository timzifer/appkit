//go:build darwin

package login

import (
	"errors"
	"testing"
)

func TestNeedsBundle(t *testing.T) {
	if _, err := Current(); !errors.Is(err, ErrNoBundle) {
		t.Fatalf("Current = %v, want ErrNoBundle", err)
	}
	for _, c := range symbols.Classes {
		if *c.Ptr == 0 {
			t.Errorf("class %s unresolved", c.Name)
		}
	}
}
