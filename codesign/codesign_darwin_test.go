//go:build darwin

package codesign

import (
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/timzifer/appkit/peer"
)

// selfToken returns the audit token of this process, through a socket pair.
func selfToken(t *testing.T) peer.Token {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fds[0]), "pair")
	defer func() { _ = f.Close() }()
	defer func() { _ = syscall.Close(fds[1]) }()
	tok, err := peer.TokenOf(f)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// systemPeer starts /usr/bin/nc, a platform binary, connected to a Unix
// socket, and returns its token and process.
func systemPeer(t *testing.T) (peer.Token, *os.Process) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	cmd := exec.Command("/usr/bin/nc", "-U", path)
	stdin, err := cmd.StdinPipe() // keeps nc waiting for input
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		cmd.Process.Kill() //nolint:errcheck // may be gone
		cmd.Wait()         //nolint:errcheck // killed
	})
	l.(*net.UnixListener).SetDeadline(time.Now().Add(30 * time.Second)) //nolint:errcheck
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	tok, err := peer.TokenOf(c.(*net.UnixConn))
	if err != nil {
		t.Fatal(err)
	}
	if tok.PID() != cmd.Process.Pid {
		t.Fatalf("token %v; want pid %d", tok, cmd.Process.Pid)
	}
	return tok, cmd.Process
}

func TestOfSelf(t *testing.T) {
	sig, err := Of(selfToken(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %+v", sig, *sig)
	// The temp dir may be under /var, a symlink to /private/var.
	exe, _ := os.Executable()
	exe, _ = filepath.EvalSymlinks(exe)
	if got, _ := filepath.EvalSymlinks(sig.Path); got != exe {
		t.Errorf("Path = %q; want %q", sig.Path, exe)
	}
	// The Go linker signs ad hoc on Apple silicon.
	if runtime.GOARCH == "arm64" && (sig.Kind != AdHoc || len(sig.CDHash) == 0 || sig.String() != "ad hoc signed") {
		t.Errorf("test binary: %v (%s), CDHash %x; want ad hoc", sig.Kind, sig, sig.CDHash)
	}
	if ok, err := Satisfies(selfToken(t), "anchor apple"); err != nil || ok {
		t.Errorf("Satisfies(self, anchor apple) = %v, %v; want false", ok, err)
	}
	// On Intel it does not sign, and what is not signed has no cdhash.
	if len(sig.CDHash) > 0 {
		if ok, err := Satisfies(selfToken(t), "cdhash H\""+hex.EncodeToString(sig.CDHash)+"\""); err != nil || !ok {
			t.Errorf("Satisfies(self, its own cdhash) = %v, %v; want true", ok, err)
		}
	}
}

func TestOfSystemProgram(t *testing.T) {
	tok, proc := systemPeer(t)
	sig, err := Of(tok)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %+v", sig, *sig)
	if sig.Kind != Platform || sig.Identifier != "com.apple.nc" || sig.Path != "/usr/bin/nc" || sig.TeamID != "" {
		t.Errorf("nc: %+v; want a platform binary com.apple.nc", *sig)
	}
	if sig.String() != "Apple (system)" {
		t.Errorf("String = %q", sig)
	}
	for req, want := range map[string]bool{
		"anchor apple": true,
		`identifier "com.apple.nc" and anchor apple`:                                        true,
		`identifier "com.apple.ssh" and anchor apple`:                                       false,
		"anchor apple generic and certificate leaf[field.1.2.840.113635.100.6.1.13] exists": false,
	} {
		if ok, err := Satisfies(tok, req); err != nil || ok != want {
			t.Errorf("Satisfies(nc, %s) = %v, %v; want %v", req, ok, err, want)
		}
	}

	// Once it has exited, the token names no process, whoever gets its PID.
	if err := proc.Kill(); err != nil {
		t.Fatal(err)
	}
	proc.Wait() //nolint:errcheck // killed
	if sig, err := Of(tok); !errors.Is(err, ErrNoProcess) {
		t.Errorf("Of after exit = %v, %v; want ErrNoProcess", sig, err)
	}
	if ok, err := Satisfies(tok, "anchor apple"); ok || !errors.Is(err, ErrNoProcess) {
		t.Errorf("Satisfies after exit = %v, %v; want ErrNoProcess", ok, err)
	}
}

func TestOfOtherExecution(t *testing.T) {
	b := selfToken(t).Bytes()
	b[28]++ // another PID version of this PID
	tok, err := peer.FromBytes(b)
	if err != nil {
		t.Fatal(err)
	}
	if sig, err := Of(tok); !errors.Is(err, ErrNoProcess) {
		t.Fatalf("Of(another version) = %v, %v; want ErrNoProcess", sig, err)
	}
}

func TestOfPID(t *testing.T) {
	sig, err := OfPID(1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("launchd: %s: %+v", sig, *sig)
	if sig.Kind != Platform || sig.Identifier != "com.apple.xpc.launchd" {
		t.Errorf("launchd: %+v; want a platform binary", *sig)
	}
	if _, err := OfPID(1 << 30); !errors.Is(err, ErrNoProcess) {
		t.Errorf("OfPID(no such pid) = %v; want ErrNoProcess", err)
	}
}

func TestBadRequirement(t *testing.T) {
	if _, err := Satisfies(selfToken(t), "anchor apple and and"); !errors.Is(err, ErrBadRequirement) {
		t.Fatalf("Satisfies(bad) = %v; want ErrBadRequirement", err)
	}
}

func TestString(t *testing.T) {
	for _, c := range []struct {
		sig  Signature
		want string
	}{
		{Signature{}, "unknown signature"},
		{Signature{Kind: Unsigned}, "unsigned"},
		{Signature{Kind: Invalid}, "invalid signature"},
		{Signature{Kind: AdHoc, Identifier: "a.out"}, "ad hoc signed"},
		{Signature{Kind: Platform}, "Apple (system)"},
		{Signature{Kind: Apple}, "Apple"},
		{Signature{Kind: AppStore, TeamID: "ABCDE12345", Signer: "Apple Mac OS Application Signing"}, "Mac App Store (ABCDE12345)"},
		{Signature{Kind: DeveloperID, TeamID: "EQHXZ8M8AV", Signer: "Developer ID Application: Google LLC (EQHXZ8M8AV)"}, "Developer ID: Google LLC (EQHXZ8M8AV)"},
		{Signature{Kind: DeveloperID, TeamID: "T", Signer: "Developer ID Application: X"}, "Developer ID: X (T)"},
		{Signature{Kind: Development, TeamID: "T", Signer: "Apple Development: Jo (T)"}, "Apple Development: Jo (T)"},
		{Signature{Kind: Other, Signer: "My CA Leaf"}, "signed by My CA Leaf"},
	} {
		if got := c.sig.String(); got != c.want {
			t.Errorf("%v: String = %q; want %q", c.sig.Kind, got, c.want)
		}
	}
	if Kind(99).String() != "Kind(99)" || DeveloperID.String() != "Developer ID" {
		t.Error("Kind.String")
	}
}
