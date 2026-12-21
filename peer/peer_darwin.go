//go:build darwin

// Package peer identifies the process on the other end of a Unix domain
// socket by its audit token, the identity the kernel recorded for it when
// it connected.
//
//	tok, err := peer.TokenOf(conn) // conn: a *net.UnixConn from Accept
//	if err != nil {
//		return err
//	}
//	log.Printf("request from %v", tok) // pid 812 (version 5667731), uid 501
//	...
//	if ok, err := tok.Running(); err != nil || !ok {
//		return errors.New("the requesting process is gone")
//	}
//
// # Why not the PID
//
// LOCAL_PEERPID gives a PID, and a PID is reused: between Accept and a later
// lookup by PID the peer may have exited and its number may belong to
// another process. Every decision made "for that PID" inherits the race.
// The audit token carries, besides the PID and the user and group IDs, the
// PID version: a number the kernel changes for every new process and every
// exec. The pair (PID, PID version) names one execution of one program; a
// Token keeps both, Running compares them with what runs now, and package
// codesign checks the code signature of exactly the process a Token names.
//
// The token is the one of the process that connected (or created the
// socket pair), taken at that moment: if it handed the descriptor to
// another process or exec'd since, the token still names the original
// execution, and Running reports false after an exec.
//
// Nothing here needs an entitlement, cgo or AppKit.
package peer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
)

const libSystem = "/usr/lib/libSystem.B.dylib"

// <sys/un.h>
const (
	solLocal       = 0 // SOL_LOCAL
	localPeerToken = 6 // LOCAL_PEERTOKEN
)

// <sys/proc_info.h>: PROC_PIDUNIQIDENTIFIERINFO and the size of struct
// proc_uniqidentifierinfo, which the public SDK does not declare (XNU's
// private header does): p_uuid[16], p_uniqueid, p_puniqueid, then
// p_idversion (int32) at offset 32.
const (
	pidUniqIdentifierInfo = 17
	uniqInfoSize          = 56
	uniqInfoIDVersion     = 32
)

// Errors.
var (
	// ErrUnsupported: the system lacks the functions this package uses,
	// or answers in a form it does not know.
	ErrUnsupported = errors.New("appkit/peer: not supported on this system")
	// ErrNotUnix: the connection is not a Unix domain socket.
	ErrNotUnix = errors.New("appkit/peer: not a Unix domain socket")
)

// Token is an audit token (audit_token_t): the identity of a process as the
// kernel recorded it. The zero Token names no process. Tokens are
// comparable; two are equal if they name the same execution with the same
// credentials.
type Token struct {
	val [8]uint32
}

// Size is the length of Bytes.
const Size = 32

// FromBytes returns the Token whose Bytes are b, such as an audit token
// another API handed over.
func FromBytes(b []byte) (Token, error) {
	var t Token
	if len(b) != Size {
		return t, fmt.Errorf("appkit/peer: an audit token has %d bytes, not %d", Size, len(b))
	}
	for i := range t.val {
		t.val[i] = binary.NativeEndian.Uint32(b[4*i:])
	}
	return t, nil
}

// Bytes returns the token as the kernel lays it out (eight 32-bit words in
// host byte order), for APIs that take an audit_token_t, such as
// SecCodeCopyGuestWithAttributes.
func (t Token) Bytes() []byte {
	b := make([]byte, Size)
	for i, v := range t.val {
		binary.NativeEndian.PutUint32(b[4*i:], v)
	}
	return b
}

// The fields, in the order of libbsm's audit_token_to_* functions.

// AuditUID returns the audit user ID: the user who logged in, kept across
// su and sudo. AUDIT_UID_UNSET (4294967295) if none was set.
func (t Token) AuditUID() int { return int(t.val[0]) }

// EUID returns the effective user ID.
func (t Token) EUID() int { return int(t.val[1]) }

// EGID returns the effective group ID.
func (t Token) EGID() int { return int(t.val[2]) }

// RUID returns the real user ID.
func (t Token) RUID() int { return int(t.val[3]) }

// RGID returns the real group ID.
func (t Token) RGID() int { return int(t.val[4]) }

// PID returns the process ID.
func (t Token) PID() int { return int(t.val[5]) }

// SessionID returns the audit session ID (ASID): processes of one login
// session share it.
func (t Token) SessionID() int { return int(t.val[6]) }

// PIDVersion returns the PID version, which changes with every new process
// and every exec.
func (t Token) PIDVersion() int { return int(t.val[7]) }

// IsZero reports whether t is the zero Token.
func (t Token) IsZero() bool { return t == Token{} }

func (t Token) String() string {
	return fmt.Sprintf("pid %d (version %d), uid %d", t.PID(), t.PIDVersion(), t.EUID())
}

// TokenOf returns the audit token of the process on the other end of c, a
// connected Unix domain socket such as a *net.UnixConn or an *os.File of
// one.
func TokenOf(c syscall.Conn) (Token, error) {
	rc, err := c.SyscallConn()
	if err != nil {
		return Token{}, fmt.Errorf("appkit/peer: %w", err)
	}
	return TokenOfRaw(rc)
}

// TokenOfRaw is TokenOf for a syscall.RawConn.
func TokenOfRaw(rc syscall.RawConn) (Token, error) {
	var (
		t    Token
		terr error
	)
	if err := rc.Control(func(fd uintptr) { t, terr = tokenOfFD(int(fd)) }); err != nil {
		return Token{}, fmt.Errorf("appkit/peer: %w", err)
	}
	return t, terr
}

func tokenOfFD(fd int) (Token, error) {
	if err := bind(); err != nil {
		return Token{}, err
	}
	// SOL_LOCAL is 0, which is IPPROTO_IP on other sockets: option 6 there
	// is something else entirely. Make sure this is a Unix socket first.
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		return Token{}, fmt.Errorf("appkit/peer: getsockname: %w", err)
	}
	if _, ok := sa.(*syscall.SockaddrUnix); !ok {
		return Token{}, ErrNotUnix
	}
	var t Token
	n := uint32(unsafe.Sizeof(t.val))
	r, _, e := purego.SyscallN(getsockopt, uintptr(fd), solLocal, localPeerToken,
		uintptr(unsafe.Pointer(&t.val)), uintptr(unsafe.Pointer(&n)))
	if int32(r) != 0 {
		return Token{}, fmt.Errorf("appkit/peer: getsockopt LOCAL_PEERTOKEN: %w", errno(e))
	}
	if n != Size {
		return Token{}, fmt.Errorf("%w (LOCAL_PEERTOKEN returned %d bytes)", ErrUnsupported, n)
	}
	return t, nil
}

// Running reports whether the process t names still runs: its PID belongs
// to the same execution (same PID version). It is false once the process
// exited, its PID went to another process, or it exec'd another program.
// It reports an error if the system refused to answer, as a sandbox may.
//
// The answer can be out of date as soon as Running returns; it suits
// refusing a request whose sender is gone, not proving that it is alive.
// Package codesign checks the token itself.
func (t Token) Running() (bool, error) {
	if t.PID() <= 0 {
		return false, nil
	}
	v, err := pidVersion(t.PID())
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v == t.PIDVersion(), nil
}

// pidVersion returns the PID version of the process that has pid now.
func pidVersion(pid int) (int, error) {
	if err := bind(); err != nil {
		return 0, err
	}
	var buf [uniqInfoSize]byte
	r, _, e := purego.SyscallN(procPidinfo, uintptr(pid), pidUniqIdentifierInfo, 0,
		uintptr(unsafe.Pointer(&buf)), uniqInfoSize)
	switch n := int32(r); {
	case n <= 0:
		if errno(e) == 0 || errno(e) == syscall.ESRCH {
			return 0, syscall.ESRCH
		}
		return 0, fmt.Errorf("appkit/peer: proc_pidinfo: %w", errno(e))
	case n != uniqInfoSize:
		return 0, fmt.Errorf("%w (proc_pidinfo returned %d bytes, want %d)", ErrUnsupported, n, uniqInfoSize)
	}
	return int(int32(binary.NativeEndian.Uint32(buf[uniqInfoIDVersion:]))), nil
}

// errno returns the errno purego.SyscallN reported: it reads errno as a
// 64-bit word, of which only the low 32 bits are errno (an int).
func errno(e uintptr) syscall.Errno { return syscall.Errno(uint32(e)) }

// C functions, resolved by bind.
var (
	getsockopt  uintptr
	procPidinfo uintptr

	bindOnce sync.Once
	bindErr  error
)

func bind() error {
	bindOnce.Do(func() {
		lib, err := purego.Dlopen(libSystem, purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			bindErr = fmt.Errorf("%w (%v)", ErrUnsupported, err)
			return
		}
		for _, fn := range []struct {
			ptr  *uintptr
			name string
		}{
			{&getsockopt, "getsockopt"},
			{&procPidinfo, "proc_pidinfo"},
		} {
			if *fn.ptr, err = purego.Dlsym(lib, fn.name); err != nil {
				bindErr = fmt.Errorf("%w (resolving %s: %v)", ErrUnsupported, fn.name, err)
				return
			}
		}
	})
	return bindErr
}
