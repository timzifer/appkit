//go:build darwin

package secureenclave

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// A Mac without a Secure Enclave (a CI runner in a VM) cannot create keys;
// the tests that need one skip there.
func sealOrSkip(t *testing.T, secret []byte, flags uint64) (keyBlob, sealed []byte) {
	t.Helper()
	keyBlob, sealed, err := seal(secret, flags)
	if err != nil {
		if ok, _ := Available(); errors.Is(err, ErrNotAvailable) || !ok {
			t.Skipf("no Secure Enclave or biometry: %v", err)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return keyBlob, sealed
}

func TestAvailable(t *testing.T) {
	ok, err := Available()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("available: %v", ok)
}

func TestSeal(t *testing.T) {
	secret := []byte("correct horse battery staple")
	keyBlob, sealed := sealOrSkip(t, secret, keyFlags)
	if len(keyBlob) == 0 || len(sealed) == 0 {
		t.Fatalf("empty result: %d, %d bytes", len(keyBlob), len(sealed))
	}
	if bytes.Contains(sealed, secret) {
		t.Fatal("sealed contains the secret")
	}
	// The key passes the check without anybody being asked.
	if err := check(keyBlob, sealed); err != nil {
		t.Fatalf("check of a new key: %v", err)
	}
	// Two seals, two keys.
	other, _ := sealOrSkip(t, secret, keyFlags)
	if bytes.Equal(keyBlob, other) {
		t.Fatal("two seals gave the same key")
	}
}

func TestOpenRefusesKeyWithoutBiometry(t *testing.T) {
	secret := []byte("secret")
	keyBlob, sealed := sealOrSkip(t, secret, acPrivateKeyUsage)
	got, err := Open(context.Background(), keyBlob, sealed, "this must not be shown")
	if !errors.Is(err, ErrBadKey) {
		t.Fatalf("Open = %q, %v; want ErrBadKey", got, err)
	}
}

func TestOpenRefusesBiometryAny(t *testing.T) {
	keyBlob, sealed := sealOrSkip(t, []byte("secret"), acPrivateKeyUsage|1<<1|acOr|acWatch)
	if _, err := Open(context.Background(), keyBlob, sealed, "this must not be shown"); !errors.Is(err, ErrBadKey) {
		t.Fatalf("Open = %v; want ErrBadKey", err)
	}
}

func TestOpenBadInput(t *testing.T) {
	_, sealed := sealOrSkip(t, []byte("secret"), keyFlags)
	ctx := context.Background()
	if _, err := Open(ctx, nil, sealed, "x"); !errors.Is(err, ErrBadKey) {
		t.Errorf("no key: %v", err)
	}
	if _, err := Open(ctx, []byte("not a key"), sealed, "x"); !errors.Is(err, ErrBadKey) {
		t.Errorf("garbage key: %v", err)
	}
	if _, err := Open(ctx, []byte("not a key"), nil, "x"); !errors.Is(err, ErrBadSealed) {
		t.Errorf("no sealed: %v", err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Open(done, []byte("k"), sealed, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: %v", err)
	}
}

func TestAccessControlConstraints(t *testing.T) {
	fresh := "<SecAccessControlRef: aku;ock(pkofn(1)cbio(pbioc()pbioh())cwtch(true));osgn(pkofn(1)cbio(pbioc()pbioh())cwtch(true));odel(true);okd(pkofn(1)cbio(pbioc()pbioh())cwtch(true));oa(true)>"
	key := "<SecAccessControlRef: aku;ock(cwtch(true)pkofn(1)cbio(pbioc(A23F)pbioh(3E1C)));odel(true);osgn(cwtch(true)pkofn(1)cbio(pbioc(A23F)pbioh(3E1C)));oa(true);okd(cwtch(true)pkofn(1)cbio(pbioc(A23F)pbioh(3E1C)))>"
	want := accessControlConstraints(fresh)
	if want == "" {
		t.Fatal("fresh access control does not parse")
	}
	if got := accessControlConstraints(key); got != want {
		t.Fatalf("key: %q\nwant %q", got, want)
	}
	for _, bad := range []string{
		"",
		"<SecAccessControlRef: aku;ock(cwtch(true)pkofn(1));odel(true);osgn(cwtch(true)pkofn(1));oa(true);okd(cwtch(true)pkofn(1))>",                                                            // no biometry
		"<SecAccessControlRef: ak;ock(pkofn(1)cbio(pbioc()pbioh())cwtch(true));osgn(pkofn(1)cbio(pbioc()pbioh())cwtch(true));odel(true);okd(pkofn(1)cbio(pbioc()pbioh())cwtch(true));oa(true)>", // other protection
		"<SecAccessControlRef: aku;ock(true);osgn(true);odel(true);okd(true);oa(true)>",
		"<SecAccessControlRef: aku;ock(cbio(>",
		"aku;ock(true)",
	} {
		if got := accessControlConstraints(bad); got != "" && got == want {
			t.Errorf("%q passes as %q", bad, got)
		}
	}
}

// TestOpenManual needs a finger: APPKIT_TEST_TOUCHID=1 go test -run Manual -v ./secureenclave
// It asks twice: touch the first time, cancel the second; a third dialog
// closes by itself after five seconds.
func TestOpenManual(t *testing.T) {
	if os.Getenv("APPKIT_TEST_TOUCHID") == "" {
		t.Skip("set APPKIT_TEST_TOUCHID=1 to try Touch ID")
	}
	secret := []byte("correct horse battery staple")
	keyBlob, sealed := sealOrSkip(t, secret, keyFlags)
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()

	got, err := Open(ctx, keyBlob, sealed, "test appkit/secureenclave (touch)")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatalf("Open = %q, want %q", got, secret)
	}
	if _, err := Open(ctx, keyBlob, sealed, "test appkit/secureenclave (cancel)"); !errors.Is(err, ErrCancelled) {
		t.Errorf("cancel: %v, want ErrCancelled", err)
	}
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := Open(short, keyBlob, sealed, "test appkit/secureenclave (wait)"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: %v, want DeadlineExceeded", err)
	}
}

func TestOpenAllBadInput(t *testing.T) {
	keyBlob, sealed := sealOrSkip(t, []byte("secret"), keyFlags)
	ctx := context.Background()
	if got, err := OpenAll(ctx, nil, "x"); got != nil || err != nil {
		t.Errorf("no items: %v, %v", got, err)
	}
	if _, err := OpenAll(ctx, []Item{{keyBlob, sealed}, {nil, sealed}}, "x"); !errors.Is(err, ErrBadKey) {
		t.Errorf("no key: %v", err)
	}
	if _, err := OpenAll(ctx, []Item{{keyBlob, sealed}, {keyBlob, nil}}, "x"); !errors.Is(err, ErrBadSealed) {
		t.Errorf("no sealed: %v", err)
	}
	// One key that opens without anybody: refused before any dialog.
	weak, weakSealed := sealOrSkip(t, []byte("secret"), acPrivateKeyUsage)
	if _, err := OpenAll(ctx, []Item{{keyBlob, sealed}, {weak, weakSealed}}, "this must not be shown"); !errors.Is(err, ErrBadKey) {
		t.Errorf("weak key: %v, want ErrBadKey", err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := OpenAll(done, []Item{{keyBlob, sealed}}, "x"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: %v", err)
	}
}

func TestWipe(t *testing.T) {
	a, b := []byte("abc"), []byte("de")
	wipe([][]byte{a, b})
	if !bytes.Equal(a, []byte{0, 0, 0}) || !bytes.Equal(b, []byte{0, 0}) {
		t.Errorf("wipe left %q, %q", a, b)
	}
}

// TestOpenAllManual needs a finger: APPKIT_TEST_TOUCHID=1 go test -run OpenAllManual -v ./secureenclave
// It asks once for three keys: touch. Then once more: cancel.
func TestOpenAllManual(t *testing.T) {
	if os.Getenv("APPKIT_TEST_TOUCHID") == "" {
		t.Skip("set APPKIT_TEST_TOUCHID=1 to try Touch ID")
	}
	secrets := [][]byte{[]byte("one"), []byte("two"), []byte("three")}
	items := make([]Item, len(secrets))
	for i, s := range secrets {
		items[i].KeyBlob, items[i].Sealed = sealOrSkip(t, s, keyFlags)
	}
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()

	start := time.Now()
	got, err := OpenAll(ctx, items, "test appkit/secureenclave: 3 keys (touch once)")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("OpenAll took %v", time.Since(start))
	for i := range secrets {
		if !bytes.Equal(got[i], secrets[i]) {
			t.Errorf("secret %d = %q, want %q", i, got[i], secrets[i])
		}
	}
	if _, err := OpenAll(ctx, items, "test appkit/secureenclave: 3 keys (cancel)"); !errors.Is(err, ErrCancelled) {
		t.Errorf("cancel: %v, want ErrCancelled", err)
	}
}
