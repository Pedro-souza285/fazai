//go:build !windows

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultSocketPathUnix(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	if got := defaultSocketPath(); got != "/run/user/1000/fazai/fazai.sock" {
		t.Fatalf("got %q", got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	want := filepath.Join(os.TempDir(), fmt.Sprintf("fazai-%d", os.Getuid()), "fazai", "fazai.sock")
	if got := defaultSocketPath(); got != want {
		t.Fatalf("fallback: got %q, want %q", got, want)
	}
	if !strings.Contains(notRunningText, "systemctl") {
		t.Fatalf("Linux guidance lost systemctl: %q", notRunningText)
	}
}

// Phase 2 semantics: the directory is forced to 0700 and the socket to 0600.
func TestListenModesUnix(t *testing.T) {
	path := shortSock(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dir.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v, want 0700", dir.Mode())
	}
	sock, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if sock.Mode().Perm() != 0o600 || sock.Mode().Type() != os.ModeSocket {
		t.Fatalf("socket mode %v, want a 0600 socket", sock.Mode())
	}
}

// The real SO_PEERCRED check, on an in-process connection, in both directions.
func TestSamePeerUnix(t *testing.T) {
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
	if !samePeer(server.(*net.UnixConn)) || !samePeer(client.(*net.UnixConn)) {
		t.Fatal("same-uid peer refused")
	}
	// A closed connection has no credentials to read: refused, not trusted.
	_ = server.Close()
	if samePeer(server.(*net.UnixConn)) {
		t.Fatal("closed connection accepted")
	}
	if _, err := dialPath(path); err != nil {
		t.Fatal(err)
	}
	if err := dialErr(filepath.Join(filepath.Dir(path), "none")); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("got %v", err)
	}
}
