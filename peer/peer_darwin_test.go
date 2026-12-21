//go:build darwin

package peer

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// pair returns both ends of a new Unix socket pair; each end's peer is this
// process.
func pair(t *testing.T) (a, b *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "pair")
		defer func() { _ = f.Close() }()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c.(*net.UnixConn)
	}
	return conn(fds[0]), conn(fds[1])
}

func TestTokenOfSelf(t *testing.T) {
	a, _ := pair(t)
	tok, err := TokenOf(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%v, gid %d, auid %d, asid %d", tok, tok.EGID(), tok.AuditUID(), tok.SessionID())
	if tok.PID() != os.Getpid() || tok.EUID() != os.Geteuid() || tok.RUID() != os.Getuid() ||
		tok.EGID() != os.Getegid() || tok.RGID() != os.Getgid() {
		t.Errorf("token %v does not match this process (pid %d, uid %d)", tok, os.Getpid(), os.Geteuid())
	}
	if tok.PIDVersion() == 0 {
		t.Error("PID version is 0")
	}
	if ok, err := tok.Running(); err != nil || !ok {
		t.Errorf("Running = %v, %v; want true", ok, err)
	}

	// The same through an *os.File.
	f, err := a.File()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if tok2, err := TokenOf(f); err != nil || tok2 != tok {
		t.Errorf("TokenOf(*os.File) = %v, %v; want %v", tok2, err, tok)
	}

	// Another PID version of this PID is another execution.
	b := tok.Bytes()
	b[28]++
	other, err := FromBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if other.PID() != tok.PID() || other.PIDVersion() == tok.PIDVersion() {
		t.Fatalf("FromBytes: %v from %v", other, tok)
	}
	if ok, err := other.Running(); err != nil || ok {
		t.Errorf("Running of another version = %v, %v; want false", ok, err)
	}
}

func TestBytesRoundTrip(t *testing.T) {
	var tok Token
	for i := range tok.val {
		tok.val[i] = uint32(i*1000 + 7)
	}
	got, err := FromBytes(tok.Bytes())
	if err != nil || got != tok {
		t.Fatalf("FromBytes(Bytes()) = %v, %v; want %v", got, err, tok)
	}
	if tok.PID() != 5007 || tok.PIDVersion() != 7007 || tok.AuditUID() != 7 {
		t.Errorf("fields in the wrong places: %v", tok.val)
	}
	if _, err := FromBytes(make([]byte, 31)); err == nil {
		t.Error("FromBytes of 31 bytes: no error")
	}
	if !(Token{}).IsZero() || tok.IsZero() {
		t.Error("IsZero")
	}
	if ok, err := (Token{}).Running(); ok || err != nil {
		t.Errorf("Running of the zero Token = %v, %v", ok, err)
	}
}

func TestNotUnix(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := TokenOf(c.(*net.TCPConn)); !errors.Is(err, ErrNotUnix) {
		t.Fatalf("TokenOf(TCP) = %v; want ErrNotUnix", err)
	}
}

// TestHelperDial is the child of TestTokenOfChild: it connects to the
// socket and waits to be killed.
func TestHelperDial(t *testing.T) {
	path := os.Getenv("APPKIT_PEER_DIAL")
	if path == "" {
		t.Skip("helper process")
	}
	c, err := net.Dial("unix", path)
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = c.Close() }()
	time.Sleep(time.Minute)
	os.Exit(0)
}

// TestTokenOfChild accepts a connection of a child process: the token names
// the child, and Running turns false once it has exited.
func TestTokenOfChild(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperDial$")
	cmd.Env = append(os.Environ(), "APPKIT_PEER_DIAL="+path)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill() //nolint:errcheck // best effort

	l.(*net.UnixListener).SetDeadline(time.Now().Add(30 * time.Second)) //nolint:errcheck
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	tok, err := TokenOf(c.(*net.UnixConn))
	if err != nil {
		t.Fatal(err)
	}
	if tok.PID() != cmd.Process.Pid {
		t.Fatalf("token %v; want pid %d", tok, cmd.Process.Pid)
	}
	if ok, err := tok.Running(); err != nil || !ok {
		t.Fatalf("Running while the child runs = %v, %v", ok, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait() //nolint:errcheck // killed
	if ok, err := tok.Running(); err != nil || ok {
		t.Fatalf("Running after the child exited = %v, %v; want false", ok, err)
	}
}

func TestRunningOfPID1(t *testing.T) {
	// launchd runs as root: proc_pidinfo answers for other users, too.
	v, err := pidVersion(1)
	if err != nil {
		t.Fatal(err)
	}
	if v <= 0 {
		t.Fatalf("PID version of launchd: %d", v)
	}
}
