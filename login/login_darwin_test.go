//go:build darwin

package login

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestNeedsBundle(t *testing.T) {
	if _, err := Current(); !errors.Is(err, ErrNoBundle) {
		t.Fatalf("Current = %v, want ErrNoBundle", err)
	}
	for _, s := range []Service{{}, MainApp(), Agent("a.plist"), LoginItem("com.example.helper"), Daemon("d.plist")} {
		if _, err := s.Status(); !errors.Is(err, ErrNoBundle) {
			t.Errorf("%s: Status = %v, want ErrNoBundle", s, err)
		}
		if err := s.Register(); !errors.Is(err, ErrNoBundle) {
			t.Errorf("%s: Register = %v, want ErrNoBundle", s, err)
		}
		if err := s.Unregister(); !errors.Is(err, ErrNoBundle) {
			t.Errorf("%s: Unregister = %v, want ErrNoBundle", s, err)
		}
	}
	for _, c := range symbols.Classes {
		if *c.Ptr == 0 {
			t.Errorf("class %s unresolved", c.Name)
		}
	}
}

func TestInvalidName(t *testing.T) {
	for _, s := range []Service{Agent(""), Agent("../x.plist"), Daemon("a/b.plist"), LoginItem("")} {
		if err := s.Register(); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Register = %v, want ErrNotFound", s, err)
		}
	}
}

func TestStatusForLegacyPlist(t *testing.T) {
	st, err := StatusForLegacyPlist(filepath.Join(t.TempDir(), "com.example.none.plist"))
	if err != nil {
		t.Fatal(err)
	}
	if st == Enabled {
		t.Fatalf("status of a missing plist = %s", st)
	}
	t.Logf("missing legacy plist: %s", st)
}
