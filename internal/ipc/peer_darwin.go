package ipc

import (
	"net"
	"os"

	"golang.org/x/sys/unix"
)

const notRunningText = "fazai is not running (start it with `fazai`)"

// samePeer serves only processes with the daemon's own uid, read with LOCAL_PEERCRED: the
// effective uid of the process that connected, taken when it did.
func samePeer(c *net.UnixConn) bool {
	raw, err := c.SyscallConn()
	if err != nil {
		return false
	}
	var cred *unix.Xucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return false
	}
	return int(cred.Uid) == os.Getuid()
}
