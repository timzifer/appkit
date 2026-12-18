//go:build darwin

package bundle

import (
	"os"
	"path/filepath"
	"testing"
)

// A test binary is not bundled.
func TestUnbundled(t *testing.T) {
	if IsBundled() {
		t.Fatal("test binary reports a bundle")
	}
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	got, _ := filepath.EvalSymlinks(ExecutablePath())
	if got != exe {
		t.Fatalf("ExecutablePath = %q, want %q", got, exe)
	}
	if Info("CFBundleIdentifier") != Identifier() {
		t.Fatal("Info and Identifier disagree")
	}
}
