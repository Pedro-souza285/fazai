package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// shortSock returns a socket path in a fresh run directory under a short temp root: t.TempDir
// carries the test name and can pass the 107-byte sun_path limit on Windows.
func shortSock(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "fz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return filepath.Join(root, "run", "fazai.sock")
}

// dialErr dials a socket expected to have no daemon, closing the client if one answers anyway.
func dialErr(path string) error {
	c, err := Dial(context.Background(), path)
	if err == nil {
		_ = c.Close()
	}
	return err
}

// startServe runs s.Serve until the returned cancel or the test's end, and joins it on cleanup
// so no listener or connection outlives the test.
func startServe(t *testing.T, s *Server) (context.Context, context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.Serve(ctx) }()
	var once sync.Once
	var result error
	join := func() error {
		once.Do(func() {
			select {
			case result = <-served:
			case <-time.After(10 * time.Second):
				result = errors.New("did not return after cancel")
			}
		})
		return result
	}
	t.Cleanup(func() {
		cancel()
		if err := join(); err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	joined := make(chan error, 1)
	go func() {
		<-ctx.Done()
		joined <- join()
	}()
	return ctx, cancel, joined
}

func TestRoundTripConcurrentAndErrors(t *testing.T) {
	path := shortSock(t)
	var s Server
	s.Handle("echo", func(ctx context.Context, p json.RawMessage) (any, error) {
		var v struct{ N int }
		_ = json.Unmarshal(p, &v)
		time.Sleep(time.Duration(10-v.N%10) * time.Millisecond) // finish out of order
		return v, nil
	})
	s.Handle("fail", func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("nope") })
	s.Handle("boom", func(context.Context, json.RawMessage) (any, error) { panic("x") })
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	ctx, _, _ := startServe(t, &s)

	var second Server
	if err := second.Listen(path); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("a second daemon must refuse to start: %v", err)
	}

	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var out struct{ N int }
			if err := c.Call(ctx, "echo", map[string]int{"N": i}, &out); err != nil || out.N != i {
				t.Errorf("call %d: %v %d", i, err, out.N)
			}
		}(i)
	}
	wg.Wait()
	if err := c.Call(ctx, "fail", nil, nil); err == nil || err.Error() != "nope" {
		t.Fatalf("error not relayed: %v", err)
	}
	if err := c.Call(ctx, "boom", nil, nil); err == nil || !strings.Contains(err.Error(), "panicked") {
		t.Fatalf("panic not contained: %v", err)
	}
	if err := c.Call(ctx, "missing", nil, nil); err == nil {
		t.Fatal("unknown method must fail")
	}
}

func TestDialWithoutDaemon(t *testing.T) {
	err := dialErr(filepath.Join(filepath.Dir(shortSock(t)), "none.sock"))
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("got %v", err)
	}
}

func TestDialWithoutSocketInExistingDir(t *testing.T) {
	path := shortSock(t)
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	defer s.ln.Close()
	err := dialErr(filepath.Join(filepath.Dir(path), "other.sock"))
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("got %v", err)
	}
}

func TestSocketPathOverride(t *testing.T) {
	t.Setenv("FAZAI_SOCKET", "")
	if got, want := SocketPath(), defaultSocketPath(); got != want {
		t.Fatalf("default: got %q, want %q", got, want)
	}
	override := filepath.Join(t.TempDir(), "x", "custom.sock")
	t.Setenv("FAZAI_SOCKET", override)
	if got := SocketPath(); got != override {
		t.Fatalf("override: got %q", got)
	}
}

// staleSocket leaves a socket file at path with nothing listening, as a crashed daemon does.
func staleSocket(t *testing.T, path string) {
	t.Helper()
	var s Server
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	ul, ok := s.ln.(*net.UnixListener)
	if !ok {
		_ = s.ln.Close()
		t.Fatalf("listener is %T", s.ln)
	}
	ul.SetUnlinkOnClose(false)
	if err := ul.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("no stale socket left: %v", err)
	}
	if fi.Mode().Type() != os.ModeSocket {
		t.Fatalf("stale path is %v, not a socket", fi.Mode())
	}
}

func TestListenReplacesStaleSocket(t *testing.T) {
	path := shortSock(t)
	staleSocket(t, path)
	var s Server
	s.Handle("ping", func(context.Context, json.RawMessage) (any, error) { return "pong", nil })
	if err := s.Listen(path); err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	startServe(t, &s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var out string
	if err := c.Call(ctx, "ping", nil, &out); err != nil || out != "pong" {
		t.Fatalf("got %q %v", out, err)
	}
}

func TestServeStopsOnCancel(t *testing.T) {
	path := shortSock(t)
	var s Server
	started := make(chan struct{})
	s.Handle("wait", func(ctx context.Context, _ json.RawMessage) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err := s.Listen(path); err != nil {
		t.Fatal(err)
	}
	_, cancel, joined := startServe(t, &s)
	defer cancel()
	c, err := Dial(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	called := make(chan error, 1)
	go func() { called <- c.Call(callCtx, "wait", nil, nil) }()
	select {
	case <-started:
	case err := <-called:
		t.Fatalf("call ended before the handler ran: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("handler never started")
	}
	cancel()
	if err := <-joined; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	select {
	case err := <-called:
		if err == nil {
			t.Fatal("call on a stopped daemon must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("call did not end after cancel")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left behind after Serve: %v", err)
	}
	if err := dialErr(path); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("dial after stop: %v", err)
	}
}
