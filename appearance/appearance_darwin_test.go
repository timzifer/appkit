//go:build darwin

package appearance

import "testing"

func TestDarkAndAccent(t *testing.T) {
	t.Logf("dark=%v accent=%v", Dark(), Accent())
	if Accent().A == 0 {
		t.Fatal("accent color is transparent")
	}
	remove, err := OnChange(func() {})
	if err != nil {
		t.Fatal(err)
	}
	remove()
	remove()
}
