//go:build darwin

// Package keychain keeps small secrets, such as an API key or a refresh
// token, as generic passwords in the user's login keychain. An item is found
// by its service and account; Keychain Access shows it under its label.
//
//	err := keychain.Set("dev.example.sync", "api-key", "Example Sync API key", key)
//	key, err := keychain.Get("dev.example.sync", "api-key")
//	if errors.Is(err, keychain.ErrNotFound) {
//		// not set yet
//	}
//	err = keychain.Delete("dev.example.sync", "api-key")
//
// Unlike secureenclave, nobody has to touch anything to read an item back:
// the keychain suits secrets a program needs without the person at hand, for
// example to sync in the background, and secureenclave those it may only
// use after Touch ID.
//
// # Who may read an item
//
// Items go into the login keychain (the legacy file-based keychain), whose
// access list on a new item trusts the program that created it, recorded by
// its code signature. That program reads, updates and deletes the item
// without a dialog. Any other program, and the same program once its
// signature changed, makes macOS ask the person first ("... wants to use
// your confidential information stored in ... in your keychain"). An ad hoc
// signature (go build signs ad hoc on Apple silicon, as does cmd/bundle)
// changes with every build, so a rebuilt program asks again; Always Allow
// then adds the new build to the item's access list. A program signed with
// a stable identity keeps its access across updates.
//
// The data protection keychain (kSecUseDataProtectionKeychain), which iOS
// uses and which would bind items to the program by its keychain access
// group instead, needs an entitlement and so a team ID and a provisioning
// profile; this package does not use it.
//
// The login keychain is unlocked while the person is logged in. A program
// that runs outside of their session (over SSH, as a launch daemon) may get
// errSecInteractionNotAllowed (-25308) or errSecNoDefaultKeychain (-25307)
// as an *Error instead.
//
// Get, Set and Delete block while macOS shows its dialog, which needs no run
// loop of the caller's; do not call them on the main thread of an
// application, whose windows would freeze meanwhile. They do not load
// AppKit.
package keychain

import (
	"bytes"
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"
)

//go:generate go run ../cmd/objcgen

const (
	securityPath  = "/System/Library/Frameworks/Security.framework/Security"
	coreFoundPath = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
)

// OSStatus codes of the Security framework.
const (
	errSecSuccess       = 0
	errSecUserCanceled  = -128
	errSecAuthFailed    = -25293
	errSecDuplicateItem = -25299
	errSecItemNotFound  = -25300
)

// Errors.
var (
	// ErrUnsupported: the system lacks the Security functions this package
	// uses.
	ErrUnsupported = errors.New("appkit/keychain: not supported on this system")
	// ErrNotFound: there is no item with this service and account.
	ErrNotFound = errors.New("appkit/keychain: item not found")
	// ErrCancelled: macOS asked the person whether this program may use the
	// item, and they chose Deny or Cancel (errSecUserCanceled,
	// errSecAuthFailed).
	ErrCancelled = errors.New("appkit/keychain: cancelled")
)

// Error is an OSStatus the Security framework returned that has no sentinel
// of its own. A sentinel error wraps one, too: errors.As finds the status
// behind ErrCancelled.
type Error struct {
	Op          string // what failed, such as "SecItemAdd"
	Status      int32  // the OSStatus
	Description string // SecCopyErrorMessageString of Status
}

func (e *Error) Error() string {
	return fmt.Sprintf("appkit/keychain: %s: %s (OSStatus %d)", e.Op, e.Description, e.Status)
}

// C functions and constants, resolved by bind.
var (
	secItemAdd                func(attrs uintptr, result *uintptr) int32
	secItemCopyMatching       func(query uintptr, result *uintptr) int32
	secItemUpdate             func(query, attrs uintptr) int32
	secItemDelete             func(query uintptr) int32
	secCopyErrorMessageString func(status int32, reserved uintptr) uintptr
	cfRelease                 func(ref uintptr)

	kSecClass                uintptr
	kSecClassGenericPassword uintptr
	kSecAttrService          uintptr
	kSecAttrAccount          uintptr
	kSecAttrLabel            uintptr
	kSecValueData            uintptr
	kSecReturnData           uintptr
	kSecMatchLimit           uintptr
	kSecMatchLimitOne        uintptr
)

var (
	bindOnce sync.Once
	bindErr  error
)

func bind() error {
	bindOnce.Do(func() {
		if err := symbols.Resolve("appkit/keychain", securityPath); err != nil {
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
		{sec, &secItemAdd, "SecItemAdd"},
		{sec, &secItemCopyMatching, "SecItemCopyMatching"},
		{sec, &secItemUpdate, "SecItemUpdate"},
		{sec, &secItemDelete, "SecItemDelete"},
		{sec, &secCopyErrorMessageString, "SecCopyErrorMessageString"},
		{cf, &cfRelease, "CFRelease"},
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
		{&kSecClass, "kSecClass"},
		{&kSecClassGenericPassword, "kSecClassGenericPassword"},
		{&kSecAttrService, "kSecAttrService"},
		{&kSecAttrAccount, "kSecAttrAccount"},
		{&kSecAttrLabel, "kSecAttrLabel"},
		{&kSecValueData, "kSecValueData"},
		{&kSecReturnData, "kSecReturnData"},
		{&kSecMatchLimit, "kSecMatchLimit"},
		{&kSecMatchLimitOne, "kSecMatchLimitOne"},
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

// Set stores secret under service and account, replacing the secret of an
// item that exists. label is the item's name in Keychain Access; "" leaves
// it to the keychain (which then shows service) or, for an item that
// exists, unchanged.
//
// Replacing the secret of an item another program created, or this one
// under another signature, makes macOS ask first (see the package
// documentation); Set then returns ErrCancelled if the person refuses.
//
// The keychain ignores an update to an empty secret, so Set replaces an
// item that exists by a new one when secret is empty; the new item's access
// list trusts this program only, and its label is label.
func Set(service, account, label string, secret []byte) error {
	if err := bind(); err != nil {
		return err
	}
	var err error
	akobjc.WithPool(func() {
		data := akobjc.NSData(secret)
		add := query(service, account)
		set(add, kSecValueData, data)
		if label != "" {
			set(add, kSecAttrLabel, akobjc.NSString(label))
		}
		s := secItemAdd(uintptr(add), nil)
		if s != errSecDuplicateItem {
			err = status("SecItemAdd", s)
			return
		}
		if len(secret) == 0 {
			// SecItemUpdate reports success for empty data but keeps the
			// old secret.
			if err = status("SecItemDelete", secItemDelete(uintptr(query(service, account)))); err == nil {
				err = status("SecItemAdd", secItemAdd(uintptr(add), nil))
			}
			return
		}
		update := dict()
		set(update, kSecValueData, data)
		if label != "" {
			set(update, kSecAttrLabel, akobjc.NSString(label))
		}
		err = status("SecItemUpdate", secItemUpdate(uintptr(query(service, account)), uintptr(update)))
	})
	return err
}

// Get returns the secret stored under service and account, or ErrNotFound.
// For an item of another program macOS asks the person first (see the
// package documentation); Get then blocks until they decide and returns
// ErrCancelled if they refuse.
func Get(service, account string) ([]byte, error) {
	if err := bind(); err != nil {
		return nil, err
	}
	var (
		secret []byte
		err    error
	)
	akobjc.WithPool(func() {
		q := query(service, account)
		set(q, kSecReturnData, objc.ID(ClsNSNumber).Send(SelNumberWithBool, true))
		set(q, kSecMatchLimit, objc.ID(kSecMatchLimitOne))
		var result uintptr
		if err = status("SecItemCopyMatching", secItemCopyMatching(uintptr(q), &result)); err != nil {
			return
		}
		if result == 0 {
			err = &Error{Op: "SecItemCopyMatching", Description: "no data returned"}
			return
		}
		defer cfRelease(result)
		secret = goBytes(objc.ID(result))
	})
	if err != nil {
		return nil, err
	}
	return secret, nil
}

// Delete removes the item stored under service and account. An item that
// does not exist is no error.
func Delete(service, account string) error {
	if err := bind(); err != nil {
		return err
	}
	var err error
	akobjc.WithPool(func() {
		err = status("SecItemDelete", secItemDelete(uintptr(query(service, account))))
	})
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// query returns a new query for the generic password of service and
// account. Inside a pool.
func query(service, account string) objc.ID {
	q := dict()
	set(q, kSecClass, objc.ID(kSecClassGenericPassword))
	set(q, kSecAttrService, akobjc.NSString(service))
	set(q, kSecAttrAccount, akobjc.NSString(account))
	return q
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

// status turns an OSStatus into nil, a sentinel wrapping an *Error, or an
// *Error. Inside a pool.
func status(op string, s int32) error {
	if s == errSecSuccess {
		return nil
	}
	e := &Error{Op: op, Status: s, Description: message(s)}
	switch s {
	case errSecItemNotFound:
		return fmt.Errorf("%w (%w)", ErrNotFound, e)
	case errSecUserCanceled, errSecAuthFailed:
		return fmt.Errorf("%w (%w)", ErrCancelled, e)
	}
	return e
}

// message returns SecCopyErrorMessageString of s.
func message(s int32) string {
	str := secCopyErrorMessageString(s, 0)
	if str == 0 {
		return "failed"
	}
	defer cfRelease(str)
	return akobjc.GoString(objc.ID(str))
}
