//go:build darwin

package keychain

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"

	akobjc "github.com/timzifer/appkit/objc"
)

// throwaway returns a service name no real item has and removes the item of
// account under it when the test ends.
func throwaway(t *testing.T, account string) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	service := "com.github.timzifer.appkit.test." + hex.EncodeToString(b)
	t.Cleanup(func() {
		if err := Delete(service, account); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	return service
}

// TestRoundTrip writes a throwaway item into the login keychain and removes
// it again. The item belongs to the test binary, so no dialog appears.
func TestRoundTrip(t *testing.T) {
	const account = "account"
	service := throwaway(t, account)

	if _, err := Get(service, account); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get before Set: %v; want ErrNotFound", err)
	}
	if err := Set(service, account, "appkit keychain test", []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := Set(service, account, "", []byte("second")); err != nil {
		t.Fatalf("Set of an existing item: %v", err)
	}
	if got, err := Get(service, account); err != nil || string(got) != "second" {
		t.Fatalf("Get = %q, %v; want \"second\"", got, err)
	}
	if _, err := Get(service, "other account"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of another account: %v; want ErrNotFound", err)
	}
	if err := Delete(service, account); err != nil {
		t.Fatal(err)
	}
	if _, err := Get(service, account); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete: %v; want ErrNotFound", err)
	}
	if err := Delete(service, account); err != nil {
		t.Errorf("Delete of a missing item: %v", err)
	}
}

// TestBinary stores a secret with every byte value, and an empty one.
func TestBinary(t *testing.T) {
	const account = "binary"
	service := throwaway(t, account)

	secret := make([]byte, 256)
	for i := range secret {
		secret[i] = byte(i)
	}
	if err := Set(service, account, "", secret); err != nil {
		t.Fatal(err)
	}
	if got, err := Get(service, account); err != nil || string(got) != string(secret) {
		t.Fatalf("Get = %x, %v", got, err)
	}
	if err := Set(service, account, "", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := Get(service, account); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("Get of an empty secret = %#v, %v; want []byte{}", got, err)
	}
}

func TestErrors(t *testing.T) {
	if err := bind(); err != nil {
		t.Fatal(err)
	}
	var err error
	akobjc.WithPool(func() { err = status("SecItemCopyMatching", errSecItemNotFound) })
	var e *Error
	if !errors.Is(err, ErrNotFound) || !errors.As(err, &e) || e.Status != errSecItemNotFound || e.Description == "" {
		t.Errorf("not found: %v", err)
	}
	akobjc.WithPool(func() { err = status("SecItemCopyMatching", errSecUserCanceled) })
	if !errors.Is(err, ErrCancelled) {
		t.Errorf("user cancelled: %v; want ErrCancelled", err)
	}
	akobjc.WithPool(func() { err = status("SecItemCopyMatching", errSecAuthFailed) })
	if !errors.Is(err, ErrCancelled) {
		t.Errorf("auth failed: %v; want ErrCancelled", err)
	}
	akobjc.WithPool(func() { err = status("SecItemAdd", -25308) })
	if !errors.As(err, &e) || e.Status != -25308 || errors.Is(err, ErrCancelled) || errors.Is(err, ErrNotFound) {
		t.Errorf("interaction not allowed: %v; want a bare *Error", err)
	}
	t.Log(err)
}
