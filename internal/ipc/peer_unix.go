//go:build !windows

package ipc

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// defaultSocketPath is $XDG_RUNTIME_DIR/fazai/fazai.sock, or a per-uid directory under the temp
// dir when XDG_RUNTIME_DIR is unset.
func defaultSocketPath() string {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("fazai-%d", os.Getuid()))
	}
	return filepath.Join(dir, "fazai", "fazai.sock")
}

// listenSocket binds path in a 0700 directory, replacing a stale socket. It fails if another
// daemon answers.
func listenSocket(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if c, err := net.DialTimeout("unix", path, 300*time.Millisecond); err == nil {
		_ = c.Close()
		return nil, fmt.Errorf("ipc: another fazai is already running (%s)", path)
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return ln, nil
}

// dialPath has nothing to check here: the server checks the client by its peer credentials.
func dialPath(path string) (string, error) { return path, nil }
