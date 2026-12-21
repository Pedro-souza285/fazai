package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

const notRunningText = "fazai is not running (start it with `fazai`)"

// sioAFUnixGetPeerPID is SIO_AF_UNIX_GETPEERPID, _WSAIOR(IOC_VENDOR, 256) from afunix.h
// (Windows 10 1803 and later): it returns the connected peer's process id as one ULONG.
const sioAFUnixGetPeerPID = 0x58000100

// staleDialTimeout bounds the probe that tells a live daemon from a stale socket file.
const staleDialTimeout = 300 * time.Millisecond

// defaultSocketPath is %LOCALAPPDATA%\fazai\run\fazai.sock, short enough for sun_path on an
// ordinary profile. The folder comes from the shell, not the environment, so a stray
// LOCALAPPDATA cannot move it. Without one the path is relative and Listen/Dial refuse it.
func defaultSocketPath() string {
	root, elem := defaultSocketDir()
	return filepath.Join(append(append([]string{root}, elem...), "fazai.sock")...)
}

func defaultSocketDir() (string, []string) {
	root, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, windows.KF_FLAG_DEFAULT)
	if err != nil {
		root = ""
	}
	return root, []string{"fazai", "run"}
}

// socketDir splits the socket's directory into a trusted root and the elements fazai owns. For
// the default path that is LOCALAPPDATA and fazai\run. For an override it is the grandparent and
// the parent: the parent is made (or must already be) private, and the grandparent is trusted as
// the caller's choice, as FAZAI_SOCKET is. path is already checked by checkWindowsSocketPath.
func socketDir(path string) (string, []string) {
	if path == filepath.Clean(defaultSocketPath()) {
		return defaultSocketDir()
	}
	dir := filepath.Dir(path)
	return filepath.Dir(dir), []string{filepath.Base(dir)}
}

// listenSocket binds path in a private directory (protected DACL, no reparse points), replacing
// only a socket file that definitely has no listener.
func listenSocket(path string) (net.Listener, error) {
	p, err := checkWindowsSocketPath(path)
	if err != nil {
		return nil, err
	}
	root, elem := socketDir(p)
	if _, err := winsys.MkdirPrivate(root, elem...); err != nil {
		return nil, fmt.Errorf("ipc: socket directory: %w", err)
	}
	if err := clearStale(p); err != nil {
		return nil, err
	}
	return net.Listen("unix", p)
}

// dialPath refuses a socket whose directory someone else could write: a socket there could
// belong to anyone. A missing directory means no daemon.
func dialPath(path string) (string, error) {
	p, err := checkWindowsSocketPath(path)
	if err != nil {
		return "", err
	}
	root, elem := socketDir(p)
	if _, err := winsys.VerifyPrivateDir(root, elem...); err != nil {
		// winsys maps NTSTATUS to Win32 errnos, whose Is covers ErrNotExist.
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%w: %v", ErrNotRunning, err)
		}
		return "", fmt.Errorf("ipc: socket directory: %w", err)
	}
	return p, nil
}

// clearStale makes p free for a new listener. Nothing there is fine. A socket that answers is
// another daemon. A socket that refuses connections is stale and is deleted through a handle
// whose identity matches the file first inspected. Any other answer (timeout, access denied,
// anything unrecognised) and anything that is not a socket are left alone, and Listen fails.
func clearStale(p string) error {
	before, err := statNoFollow(p, windows.FILE_READ_ATTRIBUTES)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ipc: inspect %s: %w", p, err)
	}
	if err := isSocket(p, before); err != nil {
		return err
	}
	c, err := net.DialTimeout("unix", p, staleDialTimeout)
	if err == nil {
		_ = c.Close()
		return fmt.Errorf("ipc: another fazai is already running (%s)", p)
	}
	if !definitelyStale(err) {
		return fmt.Errorf("ipc: cannot tell whether %s is stale, leaving it: %w", p, err)
	}
	return deleteSame(p, before)
}

// definitelyStale is true only for a refused connection: the socket file is there and nothing
// listens on it. Timeouts, access errors and the rest may hide a live or foreign listener.
func definitelyStale(err error) bool {
	return errors.Is(err, windows.WSAECONNREFUSED)
}

func isSocket(p string, fi os.FileInfo) error {
	if fi.Mode().Type() != os.ModeSocket {
		return fmt.Errorf("ipc: %s exists and is not a socket; refusing to replace it", p)
	}
	return nil
}

// deleteSame opens p itself (never a reparse target) with DELETE, checks it is still the socket
// first seen, and marks that very handle for deletion, so a file swapped in meanwhile survives.
func deleteSame(p string, before os.FileInfo) error {
	f, err := openNoFollow(p, windows.DELETE|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return fmt.Errorf("ipc: open stale socket %s: %w", p, err)
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil {
		return fmt.Errorf("ipc: inspect %s: %w", p, err)
	}
	if err := isSocket(p, now); err != nil {
		return err
	}
	if !os.SameFile(before, now) {
		return fmt.Errorf("ipc: %s changed while it was checked; leaving it", p)
	}
	// FILE_DISPOSITION_INFO is a single BOOLEAN DeleteFile.
	del := byte(1)
	if err := windows.SetFileInformationByHandle(windows.Handle(f.Fd()), windows.FileDispositionInfo, &del, 1); err != nil {
		return fmt.Errorf("ipc: remove stale socket %s: %w", p, err)
	}
	return nil
}

// statNoFollow stats p itself through a handle, so the result carries the file's identity as of
// now (os.Lstat would read it lazily, from whatever p names later).
func statNoFollow(p string, access uint32) (os.FileInfo, error) {
	f, err := openNoFollow(p, access)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Stat()
}

// openNoFollow opens p itself, a reparse point included, without sharing delete, so the file
// cannot be renamed or removed while it is held.
func openNoFollow(p string, access uint32) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	h, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	return os.NewFile(uintptr(h), p), nil
}

// samePeer serves only processes running as the daemon's own user: the socket gives the peer's
// pid, and that process's token user SID must equal ours. It is Linux's SO_PEERCRED uid check.
func samePeer(c *net.UnixConn) bool {
	return checkPeer(c) == nil
}

func checkPeer(c *net.UnixConn) error {
	// Taken before the pid is read: any process created after this cannot be the one that
	// connected, since the connection was already accepted.
	var accepted windows.Filetime
	windows.GetSystemTimePreciseAsFileTime(&accepted)
	pid, err := peerPID(c)
	if err != nil {
		return err
	}
	return matchPeer(pid, filetimeTicks(accepted), selfSID, processIdentity)
}

// peerPID asks the socket for its peer's process id; readPeerPID judges the replies.
func peerPID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	return readPeerPID(func(out *[4]byte, n *uint32) error {
		return getPeerPID(raw, out, n)
	})
}

// getPeerPID is one SIO_AF_UNIX_GETPEERPID call into out, its byte count in n.
func getPeerPID(raw syscall.RawConn, out *[4]byte, n *uint32) error {
	var ioErr error
	if err := raw.Control(func(fd uintptr) {
		ioErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0, &out[0], uint32(len(out)), n, nil, 0)
	}); err != nil {
		return err
	}
	return ioErr
}

func filetimeTicks(ft windows.Filetime) uint64 {
	return uint64(ft.HighDateTime)<<32 | uint64(ft.LowDateTime)
}

func selfSID() (string, error) {
	sid, err := winsys.CurrentUserSID()
	if err != nil {
		return "", err
	}
	return sid.String(), nil
}

// processIdentity reads pid's token user and creation time through one process handle, so both
// describe the same process even if the pid is reused meanwhile.
func processIdentity(pid uint32) (peerIdentity, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return peerIdentity{}, fmt.Errorf("open process: %w", err)
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return peerIdentity{}, fmt.Errorf("process times: %w", err)
	}
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return peerIdentity{}, fmt.Errorf("open token: %w", err)
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return peerIdentity{}, fmt.Errorf("token user: %w", err)
	}
	if tu.User.Sid == nil || !tu.User.Sid.IsValid() {
		return peerIdentity{}, errors.New("token user SID is invalid")
	}
	return peerIdentity{sid: tu.User.Sid.String(), created: filetimeTicks(created)}, nil
}
