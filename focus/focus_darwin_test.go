//go:build darwin

package focus

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStrings(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{NotDetermined.String(), "not determined"},
		{Restricted.String(), "restricted"},
		{Denied.String(), "denied"},
		{Authorized.String(), "authorized"},
		{Authorization(9).String(), "Authorization(9)"},
		{Unknown.String(), "unknown"},
		{Off.String(), "off"},
		{On.String(), "on"},
		{Status(9).String(), "Status(9)"},
	} {
		if c.got != c.want {
			t.Errorf("String() = %q, want %q", c.got, c.want)
		}
	}
}

// TestWithoutBundle: a test binary has no bundle, and nothing may reach
// INFocusStatusCenter, which would ask TCC on its behalf.
func TestWithoutBundle(t *testing.T) {
	if _, err := Current(); !errors.Is(err, ErrNoBundle) {
		t.Errorf("Current = %v, want ErrNoBundle", err)
	}
	if _, err := AuthorizationStatus(); !errors.Is(err, ErrNoBundle) {
		t.Errorf("AuthorizationStatus = %v, want ErrNoBundle", err)
	}
	if _, err := Authorize(context.Background()); !errors.Is(err, ErrNoBundle) {
		t.Errorf("Authorize = %v, want ErrNoBundle", err)
	}
}

// TestEntitled: a test binary is signed ad hoc by the linker, without
// entitlements; reading them must work and say no.
func TestEntitled(t *testing.T) {
	if entitled() {
		t.Error("entitled() = true for a test binary")
	}
}

// TestHasEntitlement signs a copy of the test binary ad hoc with an
// entitlement ad hoc signatures may carry and asks it from inside.
func TestHasEntitlement(t *testing.T) {
	if os.Getenv("APPKIT_FOCUS_CHILD") != "" {
		if !hasEntitlement("com.apple.security.get-task-allow") {
			t.Fatal("get-task-allow not seen")
		}
		if hasEntitlement(Entitlement) {
			t.Fatal(Entitlement + " seen")
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	child := filepath.Join(dir, "focus.test")
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(child, data, 0o755); err != nil {
		t.Fatal(err)
	}
	ent := filepath.Join(dir, "e.plist")
	if err := os.WriteFile(ent, []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>com.apple.security.get-task-allow</key><true/></dict></plist>
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("codesign", "-f", "-s", "-", "--entitlements", ent, child).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v\n%s", err, out)
	}
	cmd := exec.Command(child, "-test.run=^TestHasEntitlement$", "-test.v")
	cmd.Env = append(os.Environ(), "APPKIT_FOCUS_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
}
