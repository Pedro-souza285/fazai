package tray

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// busHandshakeTimeout bounds connect, auth and Hello so an unresponsive bus cannot hold the
// tray runner forever.
const busHandshakeTimeout = 5 * time.Second

// busDialSession connects to the user's session bus without ever launching one. godbus's
// ConnectSessionBus can fall back to dbus-launch, which spawns a process; the tray must not
// spawn anything. Only unix sockets are supported, which is what a desktop session uses.
func busDialSession(ctx context.Context) (*dbus.Conn, error) {
	addrs := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if addrs == "" || addrs == "autolaunch:" {
		addrs = ""
		if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
			addrs = "unix:path=" + dir + "/bus"
		}
	}
	if addrs == "" {
		return nil, errors.New("no session bus address")
	}

	var errs []error
	for _, addr := range strings.Split(addrs, ";") {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		conn, err := busDialUnixAddress(ctx, addr)
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil, errors.New("empty session bus address")
	}
	return nil, errors.Join(errs...)
}

// busUnixTarget extracts the unix socket from "unix:path=…" or "unix:abstract=…" addresses.
func busUnixTarget(addr string) (string, error) {
	rest, ok := strings.CutPrefix(addr, "unix:")
	if !ok {
		return "", fmt.Errorf("unsupported bus address %q (only unix sockets)", addr)
	}
	for _, kv := range strings.Split(rest, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		val, err := url.PathUnescape(v)
		if err != nil || val == "" {
			return "", fmt.Errorf("bad bus address %q", addr)
		}
		switch k {
		case "path":
			return val, nil
		case "abstract":
			return "@" + val, nil
		}
	}
	return "", fmt.Errorf("unsupported bus address %q (no path or abstract socket)", addr)
}

// busDialUnixAddress dials, authenticates and says Hello within busHandshakeTimeout and ctx.
// When either ends first, closing the socket unblocks godbus's reader and writer, so the
// handshake returns instead of hanging.
func busDialUnixAddress(ctx context.Context, addr string) (*dbus.Conn, error) {
	target, err := busUnixTarget(addr)
	if err != nil {
		return nil, err
	}
	hctx, cancel := context.WithTimeout(ctx, busHandshakeTimeout)
	defer cancel()

	var d net.Dialer
	nc, err := d.DialContext(hctx, "unix", target)
	if err != nil {
		return nil, err
	}
	uc, ok := nc.(*net.UnixConn)
	if !ok {
		_ = nc.Close()
		return nil, errors.New("bus socket is not a unix connection")
	}
	closed := make(chan struct{})
	stop := context.AfterFunc(hctx, func() {
		_ = uc.Close()
		close(closed)
	})
	// settle ends the callback's life: either it never ran (stop wins) or we wait for it.
	settle := func() bool {
		if stop() {
			return false
		}
		<-closed
		return true
	}

	conn, err := dbus.DialUnix(uc)
	if err == nil {
		if err = conn.Auth(nil); err == nil {
			err = conn.Hello()
		}
	}
	if settle() {
		// hctx ended and closed the socket under us.
		if conn != nil {
			_ = conn.Close()
		} else {
			_ = uc.Close()
		}
		if cerr := hctx.Err(); cerr != nil {
			return nil, cerr
		}
		return nil, errors.New("bus connection closed during handshake")
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		} else {
			_ = uc.Close()
		}
		return nil, err
	}
	return conn, nil
}
