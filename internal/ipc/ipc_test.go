package ipc

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRoundTripConcurrentAndErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "fazai.sock")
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Serve(ctx) }()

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
	_, err := Dial(context.Background(), filepath.Join(t.TempDir(), "none.sock"))
	if !errors.Is(err, ErrNotRunning) {
		t.Fatalf("got %v", err)
	}
}
