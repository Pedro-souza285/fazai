package ipc

import (
	"net"
	"os"
	"syscall"
)

const notRunningText = "fazai is not running (start it with `fazai` or `systemctl --user start fazai`)"

// samePeer serves only processes with the daemon's own uid, read with SO_PEERCRED.
func samePeer(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return false
	}
	return int(cred.Uid) == os.Getuid()
}
