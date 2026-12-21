//go:build darwin

// Package codesign describes and checks the code signature of a running
// process: which program it is, as far as its signature tells, rather than
// what it calls itself. Its name, arguments and environment are the
// process's own choice; its signature is not.
//
//	tok, err := peer.TokenOf(conn)
//	...
//	sig, err := codesign.Of(tok)
//	if err != nil {
//		return err // codesign.ErrNoProcess: the peer is gone
//	}
//	fmt.Println(sig)            // Apple (system), Developer ID: Example Inc. (TEAMID), ad hoc signed, ...
//	if sig.Kind == codesign.Platform && sig.Identifier == "com.apple.ssh" { ... }
//
//	ok, err := codesign.Satisfies(tok, `identifier "com.apple.ssh" and anchor apple`)
//
// # Which process
//
// Of and Satisfies look the process up by its audit token (package peer),
// not by its PID: the Security framework answers for the execution the
// token names and returns ErrNoProcess once that process has exited or
// exec'd, even if its PID now belongs to another one. OfPID is a
// convenience for a PID from elsewhere and inherits the race of every
// lookup by PID.
//
// # What is checked
//
// Every answer starts with SecCodeCheckValidity: the running code still
// matches its signature (the kernel's view) and the signature matches the
// program on disk. A process whose check fails is Invalid; the fields of
// its Signature are what the signature claims and prove nothing. For a
// valid signature, Kind comes from code requirements the Security
// framework evaluates against the certificate chain (anchor apple, the
// Mac App Store and Developer ID markers), not from the names of the
// certificates.
//
// Nothing here needs an entitlement, cgo or AppKit. A check takes a few
// milliseconds (the program's signature is read from disk).
package codesign

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	akobjc "github.com/timzifer/appkit/objc"
	"github.com/timzifer/appkit/peer"
)

//go:generate go run ../cmd/objcgen

const (
	securityPath  = "/System/Library/Frameworks/Security.framework/Security"
	coreFoundPath = "/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation"
)

// OSStatus codes of the Security framework (CSCommon.h).
const (
	errSecSuccess        = 0
	errSecCSUnsigned     = -67062
	errSecCSNoSuchCode   = -67065
	errSecCSReqFailed    = -67050
	errSecCSReqInvalid   = -67052
	errSecCSReqUnsupport = -67051

	// A UNIX error comes as 100000 + errno: ESRCH for a process that has
	// exited (measured on macOS 27).
	errSecUnixESRCH = 100000 + 3
)

const (
	kSecCSSigningInformation = 1 << 1
	kSecCodeSignatureAdhoc   = 0x0002
)

// Errors.
var (
	// ErrUnsupported: the system lacks the Security functions this package
	// uses.
	ErrUnsupported = errors.New("appkit/codesign: not supported on this system")
	// ErrNoProcess: no process runs that the token or PID names; for a
	// token, also once the process exec'd another program.
	ErrNoProcess = errors.New("appkit/codesign: no such process")
	// ErrBadRequirement: a requirement string Satisfies cannot compile.
	ErrBadRequirement = errors.New("appkit/codesign: invalid requirement")
)

// Error is an OSStatus the Security framework returned that has no sentinel
// of its own. A sentinel error wraps one, too.
type Error struct {
	Op          string // what failed, such as "SecCodeCheckValidity"
	Status      int32  // the OSStatus
	Description string // SecCopyErrorMessageString of Status
}

func (e *Error) Error() string {
	return fmt.Sprintf("appkit/codesign: %s: %s (OSStatus %d)", e.Op, e.Description, e.Status)
}

// Kind is what signed a program.
type Kind int

const (
	// Unknown: not determined. Of never returns it; it is the zero value
	// for callers that could not ask (another system, an error).
	Unknown Kind = iota
	// Unsigned: the program has no signature. On Apple silicon every
	// program that runs is signed at least ad hoc.
	Unsigned
	// Invalid: the program is signed, but the running code or the program
	// on disk no longer matches the signature. Signature.Err says why.
	Invalid
	// AdHoc: signed without an identity, as the linker and go build do
	// on Apple silicon; anybody can make such a signature for any program.
	AdHoc
	// Platform: part of macOS, such as /usr/bin/ssh or /usr/bin/git: an
	// Apple-signed platform binary.
	Platform
	// Apple: signed by Apple, but not part of the system.
	Apple
	// AppStore: from the Mac App Store (re-signed by Apple).
	AppStore
	// DeveloperID: signed with a Developer ID certificate, for programs a
	// registered developer distributes outside the App Store.
	DeveloperID
	// Development: signed with another certificate Apple issued to a
	// developer, such as Apple Development: a build on a developer's Mac.
	Development
	// Other: signed with a certificate that does not chain to Apple.
	Other
)

var kindNames = [...]string{"unknown", "unsigned", "invalid", "ad hoc", "platform", "Apple", "App Store", "Developer ID", "development", "other"}

func (k Kind) String() string {
	if k < 0 || int(k) >= len(kindNames) {
		return fmt.Sprintf("Kind(%d)", int(k))
	}
	return kindNames[k]
}

// Signature describes the code signature of a running process.
type Signature struct {
	Kind Kind
	// Identifier is the signing identifier, such as "com.apple.ssh" or a
	// bundle identifier; for an ad hoc signature often the file name.
	Identifier string
	// TeamID is the team identifier of the developer's certificate, ""
	// for Apple's own and for ad hoc signatures.
	TeamID string
	// Signer is the subject summary of the leaf certificate, such as
	// "Developer ID Application: Example Inc. (TEAMID)"; "" without one.
	Signer string
	// Path is the program's main executable.
	Path string
	// CDHash is the hash of the signature's code directory: it names this
	// build of the program.
	CDHash []byte
	// Err is why the check failed, for Kind Invalid; nil otherwise.
	Err error
}

// String describes the signature for people, such as "Apple (system)",
// "Developer ID: Example Inc. (TEAMID)", "ad hoc signed" or "unsigned".
func (s *Signature) String() string {
	team := func(name string) string {
		if s.TeamID != "" && !strings.Contains(name, "("+s.TeamID+")") {
			return strings.TrimSpace(name + " (" + s.TeamID + ")")
		}
		return name
	}
	switch s.Kind {
	case Unsigned:
		return "unsigned"
	case Invalid:
		return "invalid signature"
	case AdHoc:
		return "ad hoc signed"
	case Platform:
		return "Apple (system)"
	case Apple:
		return "Apple"
	case AppStore:
		return team("Mac App Store")
	case DeveloperID:
		return "Developer ID: " + team(strings.TrimPrefix(s.Signer, "Developer ID Application: "))
	case Development:
		if s.Signer != "" {
			return team(s.Signer)
		}
		return team("development signed")
	case Other:
		if s.Signer != "" {
			return "signed by " + team(s.Signer)
		}
		return team("signed")
	}
	return "unknown signature"
}

// Of returns the code signature of the process tok names.
func Of(tok peer.Token) (*Signature, error) {
	if err := bind(); err != nil {
		return nil, err
	}
	var (
		sig *Signature
		err error
	)
	akobjc.WithPool(func() {
		sig, err = describe(auditAttrs(tok))
	})
	return sig, err
}

// OfPID returns the code signature of the process that has pid now. Prefer
// Of with a token: a PID can belong to another process by the time it is
// looked up.
func OfPID(pid int) (*Signature, error) {
	if err := bind(); err != nil {
		return nil, err
	}
	var (
		sig *Signature
		err error
	)
	akobjc.WithPool(func() {
		sig, err = describe(pidAttrs(pid))
	})
	return sig, err
}

// Satisfies reports whether the process tok names has a valid signature
// that satisfies requirement, written in Apple's code requirement language,
// such as `anchor apple` or `identifier "com.apple.ssh" and anchor apple`.
// An unsigned process satisfies none. An error other than ErrNoProcess or
// ErrBadRequirement means the signature could not be checked or is invalid;
// treat it as not satisfied.
func Satisfies(tok peer.Token, requirement string) (bool, error) {
	if err := bind(); err != nil {
		return false, err
	}
	var (
		ok  bool
		err error
	)
	akobjc.WithPool(func() {
		var req uintptr
		if s := secRequirementCreateWithString(uintptr(akobjc.NSString(requirement)), 0, &req); s != errSecSuccess {
			err = fmt.Errorf("%w %q (%w)", ErrBadRequirement, requirement, newError("SecRequirementCreateWithString", s))
			return
		}
		defer cfRelease(req)
		var code uintptr
		if code, err = guest(auditAttrs(tok)); err != nil {
			return
		}
		defer cfRelease(code)
		switch s := secCodeCheckValidity(code, 0, req); s {
		case errSecSuccess:
			ok = true
		case errSecCSReqFailed, errSecCSUnsigned:
		default:
			err = status("SecCodeCheckValidity", s)
		}
	})
	return ok, err
}

// auditAttrs and pidAttrs return the guest attributes of a token or PID.
// Inside a pool.
func auditAttrs(tok peer.Token) objc.ID {
	d := objc.ID(ClsNSMutableDictionary).Send(SelDictionary)
	d.Send(SelSetObjectForKey, akobjc.NSData(tok.Bytes()), objc.ID(kSecGuestAttributeAudit))
	return d
}

func pidAttrs(pid int) objc.ID {
	d := objc.ID(ClsNSMutableDictionary).Send(SelDictionary)
	d.Send(SelSetObjectForKey, objc.ID(ClsNSNumber).Send(SelNumberWithInt, int32(pid)), objc.ID(kSecGuestAttributePid))
	return d
}

// guest returns the SecCodeRef of the process attrs name, to be released.
// Inside a pool.
func guest(attrs objc.ID) (uintptr, error) {
	var code uintptr
	if err := status("SecCodeCopyGuestWithAttributes", secCodeCopyGuestWithAttributes(0, uintptr(attrs), 0, &code)); err != nil {
		return 0, err
	}
	if code == 0 {
		return 0, ErrNoProcess
	}
	return code, nil
}

// describe looks up the process attrs name and describes its signature.
// Inside a pool.
func describe(attrs objc.ID) (*Signature, error) {
	code, err := guest(attrs)
	if err != nil {
		return nil, err
	}
	defer cfRelease(code)

	sig := &Signature{}
	valid := secCodeCheckValidity(code, 0, 0)
	switch valid {
	case errSecSuccess:
	case errSecCSUnsigned:
		sig.Kind = Unsigned
	case errSecCSNoSuchCode, errSecUnixESRCH:
		return nil, status("SecCodeCheckValidity", valid)
	default:
		sig.Kind = Invalid
		sig.Err = status("SecCodeCheckValidity", valid)
	}

	var flags uint32
	var info uintptr
	if s := secCodeCopySigningInformation(code, kSecCSSigningInformation, &info); s == errSecSuccess && info != 0 {
		defer cfRelease(info)
		d := objc.ID(info)
		get := func(key uintptr) objc.ID { return d.Send(SelObjectForKey, objc.ID(key)) }
		sig.Identifier = akobjc.GoString(get(kSecCodeInfoIdentifier))
		sig.TeamID = akobjc.GoString(get(kSecCodeInfoTeamIdentifier))
		if u := get(kSecCodeInfoMainExecutable); u != 0 {
			sig.Path = akobjc.GoString(u.Send(SelPath))
		}
		if h := get(kSecCodeInfoUnique); h != 0 {
			sig.CDHash = goBytes(h)
		}
		if f := get(kSecCodeInfoFlags); f != 0 {
			flags = objc.Send[uint32](f, SelUnsignedIntValue)
		}
		if certs := get(kSecCodeInfoCertificates); certs != 0 && objc.Send[uint](certs, SelCount) > 0 {
			if sum := secCertificateCopySubjectSummary(uintptr(certs.Send(SelObjectAtIndex, uint(0)))); sum != 0 {
				sig.Signer = akobjc.GoString(objc.ID(sum))
				cfRelease(sum)
			}
		}
		if sig.Kind == Unknown {
			sig.Kind = classify(code, flags, get(kSecCodeInfoPlatformIdentifier) != 0)
		}
	} else if sig.Kind == Unknown {
		// Valid, but no information: say no more than that.
		sig.Kind = Other
	}
	return sig, nil
}

// classify returns the Kind of a valid signature.
func classify(code uintptr, flags uint32, platform bool) Kind {
	if flags&kSecCodeSignatureAdhoc != 0 {
		return AdHoc
	}
	r, err := requirements()
	if err != nil {
		return Other
	}
	satisfies := func(req uintptr) bool { return secCodeCheckValidity(code, 0, req) == errSecSuccess }
	switch {
	case satisfies(r.apple):
		if platform {
			return Platform
		}
		return Apple
	case satisfies(r.appStore):
		return AppStore
	case satisfies(r.developerID):
		return DeveloperID
	case satisfies(r.appleGeneric):
		return Development
	}
	return Other
}

// The requirements classify checks, compiled once and kept.
type reqs struct{ apple, appStore, developerID, appleGeneric uintptr }

var (
	reqsOnce sync.Once
	reqsVal  reqs
	reqsErr  error
)

func requirements() (reqs, error) {
	reqsOnce.Do(func() {
		for _, r := range []struct {
			ptr *uintptr
			src string
		}{
			{&reqsVal.apple, "anchor apple"},
			// The Mac App Store signs with a leaf that has this marker.
			{&reqsVal.appStore, "anchor apple generic and certificate leaf[field.1.2.840.113635.100.6.1.9] exists"},
			// Apple's own designated requirement for Developer ID.
			{&reqsVal.developerID, "anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists"},
			{&reqsVal.appleGeneric, "anchor apple generic"},
		} {
			akobjc.WithPool(func() {
				if s := secRequirementCreateWithString(uintptr(akobjc.NSString(r.src)), 0, r.ptr); s != errSecSuccess && reqsErr == nil {
					reqsErr = newError("SecRequirementCreateWithString", s)
				}
			})
		}
	})
	return reqsVal, reqsErr
}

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
// *Error.
func status(op string, s int32) error {
	if s == errSecSuccess {
		return nil
	}
	e := newError(op, s)
	switch s {
	case errSecCSNoSuchCode, errSecUnixESRCH:
		return fmt.Errorf("%w (%w)", ErrNoProcess, e)
	case errSecCSReqInvalid, errSecCSReqUnsupport:
		return fmt.Errorf("%w (%w)", ErrBadRequirement, e)
	}
	return e
}

func newError(op string, s int32) *Error {
	e := &Error{Op: op, Status: s, Description: "failed"}
	akobjc.WithPool(func() {
		if str := secCopyErrorMessageString(s, 0); str != 0 {
			e.Description = akobjc.GoString(objc.ID(str))
			cfRelease(str)
		}
	})
	return e
}

// C functions and constants, resolved by bind.
var (
	secCodeCopyGuestWithAttributes   func(host, attrs, flags uintptr, guest *uintptr) int32
	secCodeCheckValidity             func(code, flags, requirement uintptr) int32
	secCodeCopySigningInformation    func(code, flags uintptr, info *uintptr) int32
	secRequirementCreateWithString   func(text, flags uintptr, req *uintptr) int32
	secCertificateCopySubjectSummary func(cert uintptr) uintptr
	secCopyErrorMessageString        func(status int32, reserved uintptr) uintptr
	cfRelease                        func(ref uintptr)

	kSecGuestAttributeAudit        uintptr
	kSecGuestAttributePid          uintptr
	kSecCodeInfoIdentifier         uintptr
	kSecCodeInfoTeamIdentifier     uintptr
	kSecCodeInfoFlags              uintptr
	kSecCodeInfoCertificates       uintptr
	kSecCodeInfoPlatformIdentifier uintptr
	kSecCodeInfoMainExecutable     uintptr
	kSecCodeInfoUnique             uintptr
)

var (
	bindOnce sync.Once
	bindErr  error
)

func bind() error {
	bindOnce.Do(func() {
		if err := symbols.Resolve("appkit/codesign", securityPath); err != nil {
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
		{sec, &secCodeCopyGuestWithAttributes, "SecCodeCopyGuestWithAttributes"},
		{sec, &secCodeCheckValidity, "SecCodeCheckValidity"},
		{sec, &secCodeCopySigningInformation, "SecCodeCopySigningInformation"},
		{sec, &secRequirementCreateWithString, "SecRequirementCreateWithString"},
		{sec, &secCertificateCopySubjectSummary, "SecCertificateCopySubjectSummary"},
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
		{&kSecGuestAttributeAudit, "kSecGuestAttributeAudit"},
		{&kSecGuestAttributePid, "kSecGuestAttributePid"},
		{&kSecCodeInfoIdentifier, "kSecCodeInfoIdentifier"},
		{&kSecCodeInfoTeamIdentifier, "kSecCodeInfoTeamIdentifier"},
		{&kSecCodeInfoFlags, "kSecCodeInfoFlags"},
		{&kSecCodeInfoCertificates, "kSecCodeInfoCertificates"},
		{&kSecCodeInfoPlatformIdentifier, "kSecCodeInfoPlatformIdentifier"},
		{&kSecCodeInfoMainExecutable, "kSecCodeInfoMainExecutable"},
		{&kSecCodeInfoUnique, "kSecCodeInfoUnique"},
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
