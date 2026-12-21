package ipc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// The helpers here hold the Windows peer and path decisions as pure functions, so they are
// tested on every platform; peer_windows.go only gathers their inputs.

// maxSocketPath is the longest socket path in bytes: sockaddr_un.sun_path holds 108 bytes and a
// path needs one of them for its terminating NUL.
const maxSocketPath = 107

// checkWindowsSocketPath accepts only an absolute path on a drive letter, below the drive root,
// whose every element (the leaf included, which MkdirPrivate never sees) passes winsys's plain
// name rule, and short enough for sun_path.
// It returns the path with backslash separators.
func checkWindowsSocketPath(path string) (string, error) {
	p := strings.ReplaceAll(path, "/", `\`)
	if len(p) < 3 || !isDriveLetter(p[0]) || p[1] != ':' || p[2] != '\\' {
		return "", fmt.Errorf("ipc: socket path %q is not an absolute path on a local drive", path)
	}
	elems := strings.Split(p[3:], `\`)
	if len(elems) < 2 {
		return "", fmt.Errorf("ipc: socket path %q must sit in a directory of its own, not a drive root", path)
	}
	for _, name := range elems {
		if err := winsys.CheckWindowsName(name); err != nil {
			return "", fmt.Errorf("ipc: socket path %q: %w", path, err)
		}
	}
	if len(p) > maxSocketPath {
		return "", fmt.Errorf("ipc: socket path %s is %d bytes, longer than the %d allowed; set FAZAI_SOCKET to a shorter path", path, len(p), maxSocketPath)
	}
	return p, nil
}

// isDriveLetter matches winsys's unexported rule for the volume of an absolute local path.
func isDriveLetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}

// readPeerPID asks for the peer's pid twice and trusts only bytes proven written. Windows
// Server 2025 answers SIO_AF_UNIX_GETPEERPID with success, the pid in the buffer and a byte count
// of 0, so the count alone cannot prove the reply. The second buffer starts as the bitwise
// complement of the first reply, so any byte the second call leaves unwritten differs from the
// first reply; identical replies mean the second call wrote all four bytes. Each count must be
// 0 or 4 (never partial), neither call may fail, and pid 0 (the idle process) is refused.
func readPeerPID(read func(out *[4]byte, n *uint32) error) (uint32, error) {
	var first, second [4]byte
	var n uint32
	if err := read(&first, &n); err != nil {
		return 0, fmt.Errorf("ipc: read peer pid: %w", err)
	}
	if n != 0 && n != 4 {
		return 0, fmt.Errorf("ipc: peer pid reply is %d bytes, want 4", n)
	}
	for i, b := range first {
		second[i] = ^b
	}
	n = 0
	if err := read(&second, &n); err != nil {
		return 0, fmt.Errorf("ipc: read peer pid: %w", err)
	}
	if n != 0 && n != 4 {
		return 0, fmt.Errorf("ipc: peer pid reply is %d bytes, want 4", n)
	}
	if first != second {
		return 0, errors.New("ipc: peer pid reply was not fully written")
	}
	pid := binary.LittleEndian.Uint32(first[:])
	if pid == 0 {
		return 0, errors.New("ipc: peer pid is 0")
	}
	return pid, nil
}

// peerIdentity is what the platform learned about a connected process.
type peerIdentity struct {
	sid     string // token user SID in string form
	created uint64 // creation time, FILETIME ticks (100 ns since 1601, UTC)
}

// matchPeer decides whether pid may be served: its token user must be ours, and it must have
// been created no later than accepted, a FILETIME taken after the accept. Both are system wall
// times read by Windows, so they compare directly; a process created after the accept cannot
// have made the connection and holds a reused pid. Every lookup failure denies.
func matchPeer(pid uint32, accepted uint64, self func() (string, error), lookup func(uint32) (peerIdentity, error)) error {
	me, err := self()
	if err != nil {
		return fmt.Errorf("ipc: own user: %w", err)
	}
	if me == "" {
		return errors.New("ipc: own user SID is empty")
	}
	id, err := lookup(pid)
	if err != nil {
		return fmt.Errorf("ipc: peer %d: %w", pid, err)
	}
	if id.sid == "" {
		return fmt.Errorf("ipc: peer %d has no user SID", pid)
	}
	if accepted == 0 || id.created == 0 || id.created > accepted {
		return fmt.Errorf("ipc: peer %d started after the connection was accepted", pid)
	}
	if id.sid != me {
		return fmt.Errorf("ipc: peer %d runs as another user", pid)
	}
	return nil
}
