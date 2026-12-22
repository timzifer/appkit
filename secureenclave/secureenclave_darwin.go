//go:build darwin

// Package secureenclave keeps a small secret so that only the person at this
// Mac can read it back, with Touch ID or a paired Apple Watch, using a key in
// the Secure Enclave. It needs no entitlement and no Apple developer account:
// it works in an unsigned, ad hoc or locally signed program, bundled or not.
//
// Seal creates a new key and encrypts the secret to it without asking
// anybody. The caller stores both results (a file with mode 0600 will do):
//
//	keyBlob, sealed, err := secureenclave.Seal(vaultKey)
//
// Open shows the system's Touch ID dialog with the caller's reason and
// returns the secret:
//
//	vaultKey, err := secureenclave.Open(ctx, keyBlob, sealed, "unlock the vault")
//	switch {
//	case errors.Is(err, secureenclave.ErrCancelled):     // the person said no
//	case errors.Is(err, secureenclave.ErrNotAvailable),  // lid closed, no finger enrolled, ...
//		errors.Is(err, secureenclave.ErrLockout):         // too many failed touches
//		// ask for the password instead
//	}
//
// # How it works
//
// The key is a P-256 key created in the Secure Enclave without
// kSecAttrIsPermanent, so it never enters the keychain (which would need the
// keychain-access-groups entitlement and so a team ID). Its private half
// leaves the Secure Enclave only wrapped by it: keyBlob is that wrapped key,
// usable on this Mac only. The secret is encrypted to the public key with
// ECIES (kSecKeyAlgorithmECIESEncryptionCofactorVariableIVX963SHA256AESGCM);
// decrypting it needs the private key, and the Secure Enclave uses that only
// after Touch ID or the watch, on every use.
//
// keyBlob is not bound to the program: any process of the user that can read
// it can ask for its use, and then the person sees that process's request
// in the dialog. The access control enforced by the Secure Enclave is
// therefore the only protection, and Open checks it before every use: it
// refuses a key that can be used without asking anybody or whose access
// control is not the one Seal gives new keys (ErrBadKey).
//
// Keys require biometry of the current set of fingers, or the watch
// (kSecAccessControlBiometryCurrentSet | kSecAccessControlOr |
// kSecAccessControlWatch). Adding or removing a finger therefore makes the
// key unusable by Touch ID: Open then fails, and the caller falls back to its
// password and seals the secret anew. A caller always needs that fallback:
// Macs without Touch ID and without a paired watch cannot open anything.
//
// OpenAll opens several secrets with one approval, such as all SSH keys of
// an agent:
//
//	secrets, err := secureenclave.OpenAll(ctx, []secureenclave.Item{{KeyBlob: k1, Sealed: s1}, {KeyBlob: k2, Sealed: s2}}, "unlock 2 SSH keys")
//
// Open blocks until the person decides. It needs no run loop and runs on any
// goroutine; do not call it on the main thread of an application, whose
// windows would freeze meanwhile.
package secureenclave

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"

	"github.com/timzifer/appkit/internal/sym"
)

//go:generate go run ../cmd/objcgen

const (
	securityPath     = "/System/Library/Frameworks/Security.framework/Security"
	localAuthPath    = "/System/Library/Frameworks/LocalAuthentication.framework/LocalAuthentication"
	coreFoundPath    = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
	osStatusDomain   = "NSOSStatusErrorDomain"
	localAuthDomain  = "com.apple.LocalAuthentication"
	keySizeInBits    = 256
	errSecUserCancel = -128
	errSecNotAllowed = -25308 // errSecInteractionNotAllowed

	// LAPolicyDeviceOwnerAuthenticationWithBiometricsOrWatch.
	policyBiometricsOrWatch = 4
)

// SecAccessControlCreateFlags.
const (
	acBiometryCurrentSet = 1 << 3
	acWatch              = 1 << 5 // kSecAccessControlWatch, kSecAccessControlCompanion since macOS 15
	acOr                 = 1 << 14
	acPrivateKeyUsage    = 1 << 30

	keyFlags = acPrivateKeyUsage | acBiometryCurrentSet | acOr | acWatch
)

// LAError codes.
const (
	laUserCancel           = -2
	laUserFallback         = -3
	laSystemCancel         = -4
	laPasscodeNotSet       = -5
	laBiometryNotAvailable = -6
	laBiometryNotEnrolled  = -7
	laBiometryLockout      = -8
	laAppCancel            = -9
	laWatchNotAvailable    = -11
	laBiometryNotPaired    = -12
	laBiometryDisconnected = -13
	laNotInteractive       = -1004
)

// Errors.
var (
	// ErrUnsupported: the system lacks the Security or LocalAuthentication
	// functions this package uses (macOS 10.15 and later have them).
	ErrUnsupported = errors.New("appkit/secureenclave: not supported on this system")
	// ErrNotAvailable: neither Touch ID nor a paired watch can be used now
	// (no Touch ID, no finger enrolled, lid closed, watch not near, no
	// Secure Enclave). Fall back to a password.
	ErrNotAvailable = errors.New("appkit/secureenclave: biometry not available")
	// ErrLockout: Touch ID is locked after too many failed attempts until
	// the login password is typed. Fall back to a password.
	ErrLockout = errors.New("appkit/secureenclave: biometry locked out")
	// ErrCancelled: the person cancelled the dialog, or another
	// authentication replaced it.
	ErrCancelled = errors.New("appkit/secureenclave: cancelled")
	// ErrBadKey: keyBlob is no key of this Mac's Secure Enclave, or it can
	// be used without Touch ID or the watch, or its access control is not
	// the one Seal gives new keys.
	ErrBadKey = errors.New("appkit/secureenclave: key refused")
	// ErrBadSealed: sealed is empty. A sealed secret of another key, or
	// one that was changed, fails only after the touch, with an *Error.
	ErrBadSealed = errors.New("appkit/secureenclave: sealed secret does not match the key")
)

// Error is an error the Security or LocalAuthentication framework returned
// that has no sentinel of its own.
type Error struct {
	Op          string // what failed, such as "SecKeyCreateRandomKey"
	Domain      string
	Code        int
	Description string
}

func (e *Error) Error() string {
	return fmt.Sprintf("appkit/secureenclave: %s: %s (%s %d)", e.Op, e.Description, e.Domain, e.Code)
}

// C functions and constants, resolved by bind.
var (
	secAccessControlCreateWithFlags func(allocator, protection uintptr, flags uint64, err *uintptr) uintptr
	secKeyCreateRandomKey           func(attrs uintptr, err *uintptr) uintptr
	secKeyCreateWithData            func(data, attrs uintptr, err *uintptr) uintptr
	secKeyCopyAttributes            func(key uintptr) uintptr
	secKeyCopyPublicKey             func(key uintptr) uintptr
	secKeyCreateEncryptedData       func(key, algorithm, plaintext uintptr, err *uintptr) uintptr
	secKeyCreateDecryptedData       func(key, algorithm, ciphertext uintptr, err *uintptr) uintptr
	cfRelease                       func(ref uintptr)
	cfCopyDescription               func(ref uintptr) uintptr

	kSecAttrKeyType                              uintptr
	kSecAttrKeyTypeECSECPrimeRandom              uintptr
	kSecAttrKeySizeInBits                        uintptr
	kSecAttrKeyClass                             uintptr
	kSecAttrKeyClassPrivate                      uintptr
	kSecAttrTokenID                              uintptr
	kSecAttrTokenIDSecureEnclave                 uintptr
	kSecPrivateKeyAttrs                          uintptr
	kSecAttrIsPermanent                          uintptr
	kSecAttrAccessControl                        uintptr
	kSecAttrAccessibleWhenUnlockedThisDeviceOnly uintptr
	kSecUseAuthenticationContext                 uintptr
	kSecKeyAlgorithmECIES                        uintptr
)

// attrTokenObjectID is the attribute of a Secure Enclave key that holds the
// wrapped private key ("toid"); CryptoKit's dataRepresentation is the same.
const attrTokenObjectID = "toid"

var (
	bindOnce sync.Once
	bindErr  error
)

func bind() error {
	bindOnce.Do(func() {
		if err := sym.Bind(); err != nil {
			bindErr = err
			return
		}
		if err := symbols.Resolve("appkit/secureenclave", localAuthPath); err != nil {
			bindErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
			return
		}
		if err := bindC(); err != nil {
			bindErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
		}
	})
	return bindErr
}

func bindC() error {
	sec, err := purego.Dlopen(securityPath, purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return err
	}
	cf, err := purego.Dlopen(coreFoundPath, purego.RTLD_GLOBAL|purego.RTLD_NOW)
	if err != nil {
		return err
	}
	for _, fn := range []struct {
		lib  uintptr
		ptr  any
		name string
	}{
		{sec, &secAccessControlCreateWithFlags, "SecAccessControlCreateWithFlags"},
		{sec, &secKeyCreateRandomKey, "SecKeyCreateRandomKey"},
		{sec, &secKeyCreateWithData, "SecKeyCreateWithData"},
		{sec, &secKeyCopyAttributes, "SecKeyCopyAttributes"},
		{sec, &secKeyCopyPublicKey, "SecKeyCopyPublicKey"},
		{sec, &secKeyCreateEncryptedData, "SecKeyCreateEncryptedData"},
		{sec, &secKeyCreateDecryptedData, "SecKeyCreateDecryptedData"},
		{cf, &cfRelease, "CFRelease"},
		{cf, &cfCopyDescription, "CFCopyDescription"},
	} {
		if _, err := purego.Dlsym(fn.lib, fn.name); err != nil {
			return fmt.Errorf("resolving %s: %w", fn.name, err)
		}
		purego.RegisterLibFunc(fn.ptr, fn.lib, fn.name)
	}
	for _, c := range []struct {
		ptr  *uintptr
		name string
	}{
		{&kSecAttrKeyType, "kSecAttrKeyType"},
		{&kSecAttrKeyTypeECSECPrimeRandom, "kSecAttrKeyTypeECSECPrimeRandom"},
		{&kSecAttrKeySizeInBits, "kSecAttrKeySizeInBits"},
		{&kSecAttrKeyClass, "kSecAttrKeyClass"},
		{&kSecAttrKeyClassPrivate, "kSecAttrKeyClassPrivate"},
		{&kSecAttrTokenID, "kSecAttrTokenID"},
		{&kSecAttrTokenIDSecureEnclave, "kSecAttrTokenIDSecureEnclave"},
		{&kSecPrivateKeyAttrs, "kSecPrivateKeyAttrs"},
		{&kSecAttrIsPermanent, "kSecAttrIsPermanent"},
		{&kSecAttrAccessControl, "kSecAttrAccessControl"},
		{&kSecAttrAccessibleWhenUnlockedThisDeviceOnly, "kSecAttrAccessibleWhenUnlockedThisDeviceOnly"},
		{&kSecUseAuthenticationContext, "kSecUseAuthenticationContext"},
		{&kSecKeyAlgorithmECIES, "kSecKeyAlgorithmECIESEncryptionCofactorVariableIVX963SHA256AESGCM"},
	} {
		addr, err := purego.Dlsym(sec, c.name)
		if err != nil {
			return fmt.Errorf("resolving %s: %w", c.name, err)
		}
		// addr is the address of a CFStringRef variable; read the variable.
		*c.ptr = **(**uintptr)(unsafe.Pointer(&addr))
		if *c.ptr == 0 {
			return fmt.Errorf("%s is NULL", c.name)
		}
	}
	return nil
}

// Available reports whether a Secure Enclave key with biometry can be used
// now: whether Touch ID with an enrolled finger, or a paired watch, is there
// (canEvaluatePolicy: with
// LAPolicyDeviceOwnerAuthenticationWithBiometricsOrWatch). false with a nil
// error means "not now"; the caller asks for its password instead. A
// closed lid, an unworn watch or a lockout can change the answer at any
// time, so ask again before each Open rather than once.
func Available() (bool, error) {
	if err := bind(); err != nil {
		return false, err
	}
	var (
		ok  bool
		err error
	)
	akobjc.WithPool(func() {
		la := newContext()
		defer akobjc.Release(la)
		var nsErr objc.ID
		if objc.Send[bool](la, SelCanEvaluatePolicyError, policyBiometricsOrWatch, &nsErr) {
			ok = true
			return
		}
		// Every LocalAuthentication error here says why not now.
		if err = mapError("canEvaluatePolicy", nsErr); errors.Is(err, ErrNotAvailable) || errors.Is(err, ErrLockout) ||
			akobjc.GoString(nsErr.Send(sym.SelDomain)) == localAuthDomain {
			err = nil
		}
	})
	return ok, err
}

// Seal creates a new Secure Enclave key and encrypts secret to it. Nothing
// is shown and nobody has to touch anything. keyBlob is the key, wrapped by
// the Secure Enclave and usable on this Mac only; sealed is the encrypted
// secret. Store both; Open needs both.
//
// Seal fails with ErrNotAvailable on a Mac without a Secure Enclave. It
// does not check that Touch ID or a watch is there: a key sealed without
// either opens once one is (see Available).
func Seal(secret []byte) (keyBlob, sealed []byte, err error) { return seal(secret, keyFlags) }

// seal is Seal with the access control flags of the key; tests create
// keys Open must refuse.
func seal(secret []byte, flags uint64) (keyBlob, sealed []byte, err error) {
	if err := bind(); err != nil {
		return nil, nil, err
	}
	akobjc.WithPool(func() {
		var cfErr uintptr
		ac := secAccessControlCreateWithFlags(0, kSecAttrAccessibleWhenUnlockedThisDeviceOnly, flags, &cfErr)
		if ac == 0 {
			err = mapError("SecAccessControlCreateWithFlags", takeError(cfErr))
			return
		}
		defer cfRelease(ac)

		priv := dict()
		set(priv, kSecAttrIsPermanent, objc.ID(ClsNSNumber).Send(SelNumberWithBool, false))
		set(priv, kSecAttrAccessControl, objc.ID(ac))
		attrs := dict()
		set(attrs, kSecAttrKeyType, objc.ID(kSecAttrKeyTypeECSECPrimeRandom))
		set(attrs, kSecAttrKeySizeInBits, objc.ID(ClsNSNumber).Send(SelNumberWithInt, int32(keySizeInBits)))
		set(attrs, kSecAttrTokenID, objc.ID(kSecAttrTokenIDSecureEnclave))
		set(attrs, kSecPrivateKeyAttrs, priv)

		key := secKeyCreateRandomKey(uintptr(attrs), &cfErr)
		if key == 0 {
			err = mapError("SecKeyCreateRandomKey", takeError(cfErr))
			if e := (*Error)(nil); errors.As(err, &e) && e.Domain == osStatusDomain {
				// No Secure Enclave (errSecUnimplemented, errSecParam, ...).
				err = fmt.Errorf("%w: %v", ErrNotAvailable, err)
			}
			return
		}
		defer cfRelease(key)

		attrsOut := secKeyCopyAttributes(key)
		if attrsOut == 0 {
			err = &Error{Op: "SecKeyCopyAttributes", Description: "no attributes"}
			return
		}
		defer cfRelease(attrsOut)
		toid := objc.ID(attrsOut).Send(sym.SelObjectForKey, akobjc.NSString(attrTokenObjectID))
		if toid == 0 {
			err = &Error{Op: "SecKeyCopyAttributes", Description: "the key has no wrapped representation"}
			return
		}
		keyBlob = goBytes(toid)

		if sealed, err = encrypt(key, secret); err != nil {
			keyBlob = nil
		}
	})
	if err != nil {
		return nil, nil, err
	}
	return keyBlob, sealed, nil
}

// encrypt encrypts plaintext to the public half of key. Inside a pool.
func encrypt(key uintptr, plaintext []byte) ([]byte, error) {
	pub := secKeyCopyPublicKey(key)
	if pub == 0 {
		return nil, &Error{Op: "SecKeyCopyPublicKey", Description: "no public key"}
	}
	defer cfRelease(pub)
	var cfErr uintptr
	ct := secKeyCreateEncryptedData(pub, kSecKeyAlgorithmECIES, uintptr(akobjc.NSData(plaintext)), &cfErr)
	if ct == 0 {
		return nil, mapError("SecKeyCreateEncryptedData", takeError(cfErr))
	}
	defer cfRelease(ct)
	return goBytes(objc.ID(ct)), nil
}

// Open asks for Touch ID or the watch with reason, shown in the system's
// dialog, and returns the secret that Seal sealed with keyBlob.
//
// It returns ErrCancelled when the person cancelled, ErrNotAvailable when
// neither Touch ID nor the watch can be used now, ErrLockout after too many
// failed touches, ErrBadKey for a key it refuses (see the package
// documentation) and ctx.Err() when ctx ended first, which also closes the
// dialog. Open blocks until one of these or the secret.
func Open(ctx context.Context, keyBlob, sealed []byte, reason string) ([]byte, error) {
	if err := bind(); err != nil {
		return nil, err
	}
	if len(keyBlob) == 0 {
		return nil, ErrBadKey
	}
	if len(sealed) == 0 {
		return nil, ErrBadSealed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// The check first, with a context that must not ask anybody.
	if err := check(keyBlob, sealed); err != nil {
		return nil, err
	}

	la := newContext()
	defer akobjc.Release(la)
	akobjc.WithPool(func() { la.Send(SelSetLocalizedReason, akobjc.NSString(reason)) })

	type result struct {
		secret []byte
		err    error
	}
	done := make(chan result, 1)
	go func() {
		var r result
		akobjc.WithPool(func() { r.secret, r.err = decrypt(la, keyBlob, sealed) })
		done <- r
	}()
	select {
	case r := <-done:
		return r.secret, r.err
	case <-ctx.Done():
		// invalidate ends a pending evaluation with LAErrorAppCancel; wait
		// for the call to return so that nothing outlives Open.
		la.Send(SelInvalidate)
		r := <-done
		if r.err == nil {
			return r.secret, nil // decided in the same instant
		}
		return nil, ctx.Err()
	}
}

// Item is one secret for OpenAll: a key and its sealed secret, as Seal
// returned them.
type Item struct {
	KeyBlob, Sealed []byte
}

// OpenAll asks once for Touch ID or the watch with reason and returns every
// secret, in the order of items. One approval covers all of them: the
// Secure Enclave accepts the authentication of the first key for the
// others, since Seal gives every key the same access control.
//
// It never asks twice. After the first secret it forbids further dialogs,
// so a key the first approval does not cover fails (ErrNotAvailable)
// instead of showing a second one. If any item fails, OpenAll returns no
// secret and overwrites those it had opened. The authentication ends with
// the call: nothing it opened stays open for later calls.
//
// It does not loosen anything: the person still approves, once, in a
// dialog that shows reason, so reason should name what is opened ("unlock
// all 3 SSH keys"). Errors are those of Open; ctx ending closes the dialog.
func OpenAll(ctx context.Context, items []Item, reason string) ([][]byte, error) {
	if err := bind(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	for i, it := range items {
		if len(it.KeyBlob) == 0 {
			return nil, fmt.Errorf("item %d: %w", i, ErrBadKey)
		}
		if len(it.Sealed) == 0 {
			return nil, fmt.Errorf("item %d: %w", i, ErrBadSealed)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, it := range items {
		if err := check(it.KeyBlob, it.Sealed); err != nil {
			return nil, fmt.Errorf("item %d: %w", i, err)
		}
	}

	la := newContext()
	defer akobjc.Release(la)
	// Whatever happens, the approval ends with the call.
	defer akobjc.WithPool(func() { la.Send(SelInvalidate) })
	akobjc.WithPool(func() { la.Send(SelSetLocalizedReason, akobjc.NSString(reason)) })

	type result struct {
		secrets [][]byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		secrets := make([][]byte, 0, len(items))
		var err error
		for i, it := range items {
			var secret []byte
			akobjc.WithPool(func() {
				if i == 1 {
					// The first decryption asked; the rest must not.
					la.Send(SelSetInteractionNotAllowed, true)
				}
				secret, err = decrypt(la, it.KeyBlob, it.Sealed)
			})
			if err != nil {
				if i > 0 {
					err = fmt.Errorf("item %d: %w", i, err)
				}
				wipe(secrets)
				done <- result{err: err}
				return
			}
			secrets = append(secrets, secret)
		}
		done <- result{secrets: secrets}
	}()
	select {
	case r := <-done:
		return r.secrets, r.err
	case <-ctx.Done():
		la.Send(SelInvalidate)
		r := <-done
		if r.err == nil {
			return r.secrets, nil // decided in the same instant
		}
		return nil, ctx.Err()
	}
}

// wipe overwrites secrets.
func wipe(secrets [][]byte) {
	for _, s := range secrets {
		clear(s)
	}
}

// check refuses a key that is not a Secure Enclave key of this Mac, whose
// access control differs from the one Seal gives new keys, or that the
// Secure Enclave uses without asking anybody.
func check(keyBlob, sealed []byte) error {
	var err error
	akobjc.WithPool(func() {
		la := newContext()
		defer akobjc.Release(la)
		la.Send(SelSetInteractionNotAllowed, true)

		key, kerr := restore(la, keyBlob)
		if kerr != nil {
			err = kerr
			return
		}
		defer cfRelease(key)
		if err = checkAccessControl(key); err != nil {
			return
		}
		var cfErr uintptr
		pt := secKeyCreateDecryptedData(key, kSecKeyAlgorithmECIES, uintptr(akobjc.NSData(sealed)), &cfErr)
		if pt != 0 {
			cfRelease(pt)
			err = fmt.Errorf("%w: it can be used without Touch ID or the watch", ErrBadKey)
			return
		}
		// Refused for want of the person: as it should be. Anything else
		// (a sealed secret of another key, ...) shows up again in decrypt.
		_ = takeError(cfErr)
	})
	return err
}

// checkAccessControl compares the access control of key with the one Seal
// gives new keys. Inside a pool.
func checkAccessControl(key uintptr) error {
	attrs := secKeyCopyAttributes(key)
	if attrs == 0 {
		return fmt.Errorf("%w: no attributes", ErrBadKey)
	}
	defer cfRelease(attrs)
	have := objc.ID(attrs).Send(sym.SelObjectForKey, objc.ID(kSecAttrAccessControl))
	if have == 0 {
		return fmt.Errorf("%w: no access control", ErrBadKey)
	}
	want, err := wantAccessControl()
	if err != nil {
		return err
	}
	if got := accessControlConstraints(describe(uintptr(have))); got == "" || got != want {
		return fmt.Errorf("%w: access control %q, want %q", ErrBadKey, got, want)
	}
	return nil
}

var (
	wantOnce sync.Once
	wantDesc string
	wantErr  error
)

// wantAccessControl is the description of the access control new keys
// get.
func wantAccessControl() (string, error) {
	wantOnce.Do(func() {
		akobjc.WithPool(func() {
			var cfErr uintptr
			ac := secAccessControlCreateWithFlags(0, kSecAttrAccessibleWhenUnlockedThisDeviceOnly, keyFlags, &cfErr)
			if ac == 0 {
				wantErr = mapError("SecAccessControlCreateWithFlags", takeError(cfErr))
				return
			}
			defer cfRelease(ac)
			if wantDesc = accessControlConstraints(describe(ac)); wantDesc == "" {
				wantErr = fmt.Errorf("%w: cannot read the access control of new keys", ErrUnsupported)
			}
		})
	})
	return wantDesc, wantErr
}

// restore turns keyBlob back into a key reference that authenticates with
// la. The caller releases the key. Inside a pool.
func restore(la objc.ID, keyBlob []byte) (uintptr, error) {
	attrs := dict()
	set(attrs, kSecAttrKeyType, objc.ID(kSecAttrKeyTypeECSECPrimeRandom))
	set(attrs, kSecAttrKeyClass, objc.ID(kSecAttrKeyClassPrivate))
	set(attrs, kSecAttrTokenID, objc.ID(kSecAttrTokenIDSecureEnclave))
	set(attrs, uintptr(akobjc.NSString(attrTokenObjectID)), akobjc.NSData(keyBlob))
	set(attrs, kSecUseAuthenticationContext, la)
	var cfErr uintptr
	key := secKeyCreateWithData(uintptr(objc.ID(ClsNSData).Send(SelData)), uintptr(attrs), &cfErr)
	if key == 0 {
		return 0, fmt.Errorf("%w: %v", ErrBadKey, mapError("SecKeyCreateWithData", takeError(cfErr)))
	}
	return key, nil
}

// decrypt restores the key with la and decrypts sealed; this is where the
// dialog appears. Inside a pool.
func decrypt(la objc.ID, keyBlob, sealed []byte) ([]byte, error) {
	key, err := restore(la, keyBlob)
	if err != nil {
		return nil, err
	}
	defer cfRelease(key)
	var cfErr uintptr
	pt := secKeyCreateDecryptedData(key, kSecKeyAlgorithmECIES, uintptr(akobjc.NSData(sealed)), &cfErr)
	if pt == 0 {
		return nil, mapError("SecKeyCreateDecryptedData", takeError(cfErr))
	}
	defer cfRelease(pt)
	return goBytes(objc.ID(pt)), nil
}

// newContext returns a new LAContext, retained: release it.
func newContext() objc.ID {
	return objc.ID(ClsLAContext).Send(sym.SelAlloc).Send(sym.SelInit)
}

func dict() objc.ID { return objc.ID(ClsNSMutableDictionary).Send(SelDictionary) }

func set(d objc.ID, key uintptr, value objc.ID) { d.Send(SelSetObjectForKey, value, objc.ID(key)) }

// goBytes copies an NSData (or CFData) into a Go slice.
func goBytes(d objc.ID) []byte {
	n := objc.Send[uint](d, SelLength)
	if n == 0 {
		return []byte{}
	}
	p := objc.Send[unsafe.Pointer](d, SelBytes)
	return bytes.Clone(unsafe.Slice((*byte)(p), n))
}

// describe returns CFCopyDescription of ref.
func describe(ref uintptr) string {
	s := cfCopyDescription(ref)
	if s == 0 {
		return ""
	}
	defer cfRelease(s)
	return akobjc.GoString(objc.ID(s))
}

// takeError hands a CFErrorRef that a Create function returned to the
// current autorelease pool, so it can be read as NSError and is freed with
// the pool.
func takeError(cfErr uintptr) objc.ID {
	if cfErr == 0 {
		return 0
	}
	return objc.ID(cfErr).Send(sym.SelAutorelease)
}

// mapError turns an NSError into a sentinel or an *Error.
func mapError(op string, nsErr objc.ID) error {
	if nsErr == 0 {
		return &Error{Op: op, Description: "failed"}
	}
	e := &Error{
		Op:          op,
		Domain:      akobjc.GoString(nsErr.Send(sym.SelDomain)),
		Code:        objc.Send[int](nsErr, sym.SelCode),
		Description: akobjc.GoString(nsErr.Send(sym.SelLocalizedDescription)),
	}
	if s := sentinel(e.Domain, e.Code); s != nil {
		return fmt.Errorf("%w (%w)", s, e)
	}
	return e
}

func sentinel(domain string, code int) error {
	switch domain {
	case localAuthDomain:
		switch code {
		case laUserCancel, laSystemCancel, laAppCancel, laUserFallback:
			return ErrCancelled
		case laBiometryNotAvailable, laBiometryNotEnrolled, laPasscodeNotSet, laWatchNotAvailable,
			laBiometryNotPaired, laBiometryDisconnected, laNotInteractive:
			return ErrNotAvailable
		case laBiometryLockout:
			return ErrLockout
		}
	case osStatusDomain:
		switch code {
		case errSecUserCancel:
			return ErrCancelled
		case errSecNotAllowed:
			return ErrNotAvailable
		}
	}
	return nil
}

// accessControlConstraints turns the description of a SecAccessControl
// into a canonical form that two access controls with the same flags share:
//
//	<SecAccessControlRef: aku;ock(pkofn(1)cbio(pbioc()pbioh())cwtch(true));...>
//
// Operations (ock, osgn, ...) and the constraints in each are sorted, since
// a key's access control lists them in another order than a new one, and
// the values of pbioc and pbioh, which hold the hashes of the enrolled
// fingers once a key was created, are dropped. "" when desc does not parse.
func accessControlConstraints(desc string) string {
	const prefix, suffix = "<SecAccessControlRef: ", ">"
	if !strings.HasPrefix(desc, prefix) || !strings.HasSuffix(desc, suffix) {
		return ""
	}
	parts, ok := splitTop(desc[len(prefix):len(desc)-len(suffix)], ';')
	if !ok || len(parts) == 0 {
		return ""
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		c, ok := canonicalNode(p)
		if !ok {
			return ""
		}
		out = append(out, c)
	}
	sort.Strings(out)
	return strings.Join(out, ";")
}

// canonicalNode canonicalizes "name" or "name(literal)" or
// "name(child child ...)" with the children written one after the other.
func canonicalNode(s string) (string, bool) {
	open := strings.IndexByte(s, '(')
	if open < 0 {
		return s, s != "" && !strings.ContainsAny(s, ");")
	}
	if open == 0 || !strings.HasSuffix(s, ")") {
		return "", false
	}
	name, inner := s[:open], s[open+1:len(s)-1]
	if !strings.ContainsRune(inner, '(') {
		if strings.ContainsRune(inner, ')') {
			return "", false
		}
		if name == "pbioc" || name == "pbioh" {
			inner = ""
		}
		return name + "(" + inner + ")", true
	}
	var children []string
	for inner != "" {
		end, ok := nodeEnd(inner)
		if !ok {
			return "", false
		}
		c, ok := canonicalNode(inner[:end])
		if !ok {
			return "", false
		}
		children = append(children, c)
		inner = inner[end:]
	}
	sort.Strings(children)
	return name + "(" + strings.Join(children, "") + ")", true
}

// nodeEnd returns the length of the first "name(...)" of s.
func nodeEnd(s string) (int, bool) {
	open := strings.IndexByte(s, '(')
	if open <= 0 {
		return 0, false
	}
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

// splitTop splits s at sep outside of parentheses.
func splitTop(s string, sep byte) ([]string, bool) {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil, false
			}
		case sep:
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, false
	}
	return append(parts, s[start:]), true
}
