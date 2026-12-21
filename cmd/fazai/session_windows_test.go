//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckSessionIDWindows(t *testing.T) {
	lookupErr := errors.New("access denied")
	cases := []struct {
		name    string
		opts    daemonOptions
		id      uint32
		err     error
		wantErr string // "" means the daemon may start
		calls   int
	}{
		{name: "user session", id: 1, calls: 1},
		{name: "remote session", id: 7, calls: 1},
		{name: "headless user session", opts: daemonOptions{Headless: true}, id: 2, calls: 1},
		{name: "service session", id: 0, wantErr: "session 0", calls: 1},
		{name: "headless service session", opts: daemonOptions{Headless: true}, id: 0, wantErr: "session 0", calls: 1},
		{name: "lookup failure fails closed", id: 1, err: lookupErr, wantErr: "can't tell which Windows session", calls: 1},
		{name: "demo needs no session", opts: daemonOptions{Demo: true}, id: 0, err: lookupErr, calls: 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			err := checkSessionID(c.opts, func() (uint32, error) { calls++; return c.id, c.err })
			if calls != c.calls {
				t.Fatalf("session looked up %d times, want %d", calls, c.calls)
			}
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err %v, want it to mention %q", err, c.wantErr)
			}
			if c.err != nil && !errors.Is(err, c.err) {
				t.Fatalf("err %v does not wrap the lookup failure", err)
			}
			if strings.Contains(err.Error(), "WAYLAND") || strings.Contains(err.Error(), "!") {
				t.Fatalf("message %q names Wayland or shouts", err)
			}
		})
	}
}

// The real lookup answers in any session the tests run in; its value depends on the runner (a
// CI service may be session 0), so only the plumbing is checked here.
func TestCurrentSessionIDAnswers(t *testing.T) {
	if _, err := currentSessionID(); err != nil {
		t.Fatalf("session lookup: %v", err)
	}
	if err := checkSession(daemonOptions{Demo: true}, nil); err != nil {
		t.Fatalf("demo: %v", err)
	}
}
