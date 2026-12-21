package ipc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

func TestDefaultSocketPathWindows(t *testing.T) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCALAPPDATA", `C:\elsewhere`)
	got := defaultSocketPath()
	if want := filepath.Join(root, "fazai", "run", "fazai.sock"); got != want {
		t.Fatalf("got %q, want %q (the shell folder, not the environment)", got, want)
	}
	if _, err := checkWindowsSocketPath(got); err != nil {
		t.Fatalf("default path is unusable: %v", err)
	}
	r, elem := socketDir(got)
	if r != root || strings.Join(elem, `\`) != `fazai\run` {
		t.Fatalf("default split: %q %q", r, elem)
	}
	if strings.Contains(notRunningText, "systemctl") {
		t.Fatalf("Windows guidance names systemctl: %q", notRunningText)
	}
}

func TestSocketDirOverride(t *testing.T) {
	r, elem := socketDir(`C:\tmp\fz\run\fazai.sock`)
	if r != `C:\tmp\fz` || len(elem) != 1 || elem[0] != "run" {
		t.Fatalf("got %q %q", r, elem)
	}
}

func TestListenMakesPrivateDir(t *testing.T) {
	path := shortSock(t)
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	if _, err := winsys.VerifyPrivateDir(filepath.Dir(filepath.Dir(path)), "run"); err != nil {
		t.Fatalf("socket directory is not private: %v", err)
	}
}

// broadDir makes dir with a protected DACL that also grants Everyone.
func broadDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	me, err := selfSID()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;" + me + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func TestBroadDirectoryRefused(t *testing.T) {
	path := shortSock(t)
	broadDir(t, filepath.Dir(path))
	keep := filepath.Join(filepath.Dir(path), "keep.txt")
	if err := os.WriteFile(keep, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Listen(path); err == nil {
		_ = s.ln.Close()
		t.Fatal("Listen in a directory Everyone can write must fail")
	}
	c, err := Dial(context.Background(), path)
	if err == nil {
		_ = c.Close()
	}
	if err == nil || errors.Is(err, ErrNotRunning) {
		t.Fatalf("Dial into a broad directory: %v", err)
	}
	if b, err := os.ReadFile(keep); err != nil || string(b) != "mine" {
		t.Fatalf("unrelated file touched: %q %v", b, err)
	}
}

func TestListenRefusesUnsafePaths(t *testing.T) {
	root := filepath.Dir(filepath.Dir(shortSock(t)))
	for _, p := range []string{
		root + `\run\fazai.sock:x`,
		root + `\run\NUL`,
		root + `\run\fazai.sock.`,
		root + `\run \fazai.sock`,
		`C:\fazai.sock`,
		`run\fazai.sock`,
		root + `\` + strings.Repeat("a", maxSocketPath) + `\fazai.sock`,
	} {
		var s Server
		if err := s.Listen(p); err == nil {
			_ = s.ln.Close()
			t.Errorf("Listen(%q) must fail", p)
		}
		if c, err := Dial(context.Background(), p); err == nil {
			_ = c.Close()
			t.Errorf("Dial(%q) must fail", p)
		}
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("refused paths created %v %v", entries, err)
	}
}

func TestListenKeepsNonSockets(t *testing.T) {
	path := shortSock(t)
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	_ = s.ln.Close()
	if err := os.WriteFile(path, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(path); err == nil || !strings.Contains(err.Error(), "not a socket") {
		closeOnSuccess(s.ln, err)
		t.Fatalf("regular file: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "not a socket" {
		t.Fatalf("regular file touched: %q %v", b, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Listen(path); err == nil || !strings.Contains(err.Error(), "not a socket") {
		closeOnSuccess(s.ln, err)
		t.Fatalf("directory: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		t.Fatalf("directory touched: %v", err)
	}
}

func TestDefinitelyStale(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", windows.WSAECONNREFUSED)}
	if !definitelyStale(refused) {
		t.Fatal("refused connection must count as stale")
	}
	for _, err := range []error{
		&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", windows.WSAETIMEDOUT)},
		&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", windows.WSAEACCES)},
		&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", windows.ERROR_ACCESS_DENIED)},
		&net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)},
		context.DeadlineExceeded,
		errors.New("unknown"),
	} {
		if definitelyStale(err) {
			t.Errorf("%v must not count as stale", err)
		}
	}
}

// A socket swapped in after the first look survives: identity is rechecked on the handle that
// deletes.
func TestDeleteSameRefusesReplacement(t *testing.T) {
	path := shortSock(t)
	staleSocket(t, path)
	before, err := statNoFollow(path, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	staleSocket(t, path)
	if err := deleteSame(path, before); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("replacement deleted or wrong error: %v", err)
	}
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Fatalf("replacement socket gone: %v", err)
	}
	now, err := statNoFollow(path, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteSame(path, now); err != nil {
		t.Fatalf("matching socket not deleted: %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale socket still there: %v", err)
	}
}

// The real peer check on an in-process connection, in both directions.
func TestCheckPeerSameProcess(t *testing.T) {
	path := shortSock(t)
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, err := s.ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	getpid := os.Getpid()
	if getpid <= 0 || uint64(getpid) > math.MaxUint32 {
		t.Fatalf("os.Getpid() = %d does not fit a Windows process id", getpid)
	}
	self := uint32(getpid)
	for _, end := range []struct {
		name string
		conn *net.UnixConn
	}{{"server", server.(*net.UnixConn)}, {"client", client.(*net.UnixConn)}} {
		pid, err := peerPID(end.conn)
		if err != nil || pid != self {
			t.Errorf("%s side: peer pid %d %v, want %d; raw replies: %s", end.name, pid, err, self, rawPIDReplies(end.conn))
			continue
		}
		if err := checkPeer(end.conn); err != nil {
			t.Errorf("%s side: %v", end.name, err)
		}
	}
	_ = server.Close()
	if samePeer(server.(*net.UnixConn)) {
		t.Fatal("closed connection accepted")
	}
}

func TestProcessIdentity(t *testing.T) {
	me, err := selfSID()
	if err != nil {
		t.Fatal(err)
	}
	id, err := processIdentity(windows.GetCurrentProcessId())
	if err != nil {
		t.Fatal(err)
	}
	var now windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&now)
	if id.sid != me || id.created == 0 || id.created > filetimeTicks(now) {
		t.Fatalf("self: %+v, want sid %s created before %d", id, me, filetimeTicks(now))
	}
	if _, err := processIdentity(0); err == nil {
		t.Fatal("pid 0 must fail")
	}
	if _, err := processIdentity(0xfffffff0); err == nil {
		t.Fatal("a pid nobody holds must fail")
	}
	// The System process (pid 4) is another owner, or unreadable: refused either way, unless
	// the test itself runs as SYSTEM, where it is the same owner.
	if me != "S-1-5-18" {
		if err := matchPeer(4, filetimeTicks(now), selfSID, processIdentity); err == nil {
			t.Fatal("System process accepted as a peer")
		}
	}
	// A process that cannot predate the accept is a reused pid.
	if err := matchPeer(windows.GetCurrentProcessId(), id.created-1, selfSID, processIdentity); err == nil {
		t.Fatal("process newer than the accept accepted")
	}
}

// closeOnSuccess closes a listener a Listen expected to fail returned anyway.
func closeOnSuccess(ln net.Listener, err error) {
	if err == nil && ln != nil {
		_ = ln.Close()
	}
}

// rawPIDReplies describes two raw SIO_AF_UNIX_GETPEERPID calls over opposite sentinels, so a
// native failure shows what this Windows build actually writes and counts.
func rawPIDReplies(c *net.UnixConn) string {
	raw, err := c.SyscallConn()
	if err != nil {
		return err.Error()
	}
	var b strings.Builder
	for _, fill := range []byte{0x00, 0xff} {
		out := [4]byte{fill, fill, fill, fill}
		n := uint32(0xdead)
		err := getPeerPID(raw, &out, &n)
		fmt.Fprintf(&b, "[fill %#02x: out % x, n %d, err %v] ", fill, out, n, err)
	}
	return b.String()
}
