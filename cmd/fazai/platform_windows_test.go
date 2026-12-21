//go:build windows

package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// The accessibility check's texts from internal/health on Windows and the exact lines doctor prints
// for them, title column included. The lines are spelled out so a changed title or layout fails.
const (
	a11ySkippedText = "UI Automation isn't checked in this build"
	a11yMissingText = "UI Automation isn't available"
	a11ySkippedLine = "  skip  UI Automation      UI Automation isn't checked in this build\n"
	a11yMissingLine = "  warn  UI Automation      UI Automation isn't available\n"
)

// posixOnly skips a test whose fixtures are POSIX: shell scripts posing as an agent CLI, /home
// paths, Linux desktop helpers or the AT-SPI backend. The Windows behavior has tests of its own.
func posixOnly(t *testing.T) {
	t.Helper()
	t.Skip("POSIX fixtures")
}

// writeSettingsFixture writes cfg\fazai\settings.json the way the settings store expects to find
// it on Windows: a directory and a file whose protected DACLs grant only the user. cfg itself is
// the trusted root, as an injected XDG_CONFIG_HOME is.
func writeSettingsFixture(t *testing.T, cfg string, data []byte) {
	t.Helper()
	dir, err := winsys.MkdirPrivate(cfg, "fazai")
	if err != nil {
		t.Fatal(err)
	}
	if err := winsys.WritePrivateFile(dir, "settings.json", data); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareDPI(t *testing.T) {
	refused := errors.New("access denied: unaware mode already set")
	cases := []struct {
		name    string
		opts    daemonOptions
		err     error
		wantErr bool
	}{
		{name: "aware", err: nil},
		{name: "demo aware", opts: daemonOptions{Demo: true}},
		{name: "refused stops the daemon", err: refused, wantErr: true},
		{name: "refused stops a headless daemon", opts: daemonOptions{Headless: true}, err: refused, wantErr: true},
		{name: "refused only warns in the demo", opts: daemonOptions{Demo: true}, err: refused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			err := prepareDPI(c.opts, func() error { calls++; return c.err })
			if calls != 1 {
				t.Fatalf("EnableDPIAwareness called %d times, want once", calls)
			}
			if !c.wantErr {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if !errors.Is(err, c.err) || !strings.Contains(err.Error(), "DPI") {
				t.Fatalf("err %v, want the DPI failure wrapped", err)
			}
		})
	}
}

type fakePingCloser struct {
	pingErr, closeErr error
	pings, closes     int
}

func (f *fakePingCloser) Ping(context.Context) error { f.pings++; return f.pingErr }
func (f *fakePingCloser) Close() error               { f.closes++; return f.closeErr }

// The UI Automation probe always closes the backend it started, and a close failure is never
// hidden: not behind a ping failure, and never turned into success.
func TestPingAndClose(t *testing.T) {
	pingErr := errors.New("UI Automation refused")
	closeErr := errors.New("worker stuck")
	cases := []struct {
		name               string
		pingErr, closeErr  error
		wantPing, wantShut bool
	}{
		{name: "reachable"},
		{name: "ping fails", pingErr: pingErr, wantPing: true},
		{name: "close fails", closeErr: closeErr, wantShut: true},
		{name: "both fail", pingErr: pingErr, closeErr: closeErr, wantPing: true, wantShut: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakePingCloser{pingErr: c.pingErr, closeErr: c.closeErr}
			err := pingAndClose(context.Background(), f)
			if f.pings != 1 || f.closes != 1 {
				t.Fatalf("pinged %d, closed %d times; want once each", f.pings, f.closes)
			}
			if (err == nil) != (!c.wantPing && !c.wantShut) {
				t.Fatalf("err %v", err)
			}
			if c.wantPing && !errors.Is(err, pingErr) {
				t.Errorf("err %v lacks the ping failure", err)
			}
			if c.wantShut && (!errors.Is(err, closeErr) || !strings.Contains(err.Error(), "closing UI Automation")) {
				t.Errorf("err %v lacks the close failure", err)
			}
		})
	}
}

// The Windows probe set checks input and capture in one desktop probe and UI Automation in
// another. The probes are not run: they would ask the real desktop.
func TestDesktopProbesWindows(t *testing.T) {
	probes := desktopProbes()
	if len(probes) != 2 {
		t.Fatalf("%d desktop probes, want 2", len(probes))
	}
	got := []string{}
	for _, p := range probes {
		if p.Run == nil {
			t.Fatalf("probe %v has no Run", p.Checks)
		}
		var cs []string
		for _, c := range p.Checks {
			cs = append(cs, string(c))
		}
		got = append(got, strings.Join(cs, "+"))
	}
	want := string(health.Input) + "+" + string(health.Capture) + "," + string(health.A11y)
	if strings.Join(got, ",") != want {
		t.Fatalf("desktop probes cover %v, want %s", got, want)
	}
}

// The production backends open nothing when built, and the core can own and close both the
// capture state and the UI Automation worker.
func TestDesktopBackendsAreOwnable(t *testing.T) {
	b := desktopBackends()
	if b.Screen == nil || b.Input == nil || b.Windows == nil || b.A11y == nil {
		t.Fatalf("missing backend: %+v", b)
	}
	sc, ok := b.Screen.(io.Closer)
	if !ok {
		t.Fatalf("screen %T is not closable", b.Screen)
	}
	ac, ok := b.A11y.(io.Closer)
	if !ok {
		t.Fatalf("accessibility %T is not closable", b.A11y)
	}
	if err := sc.Close(); err != nil {
		t.Errorf("screen Close: %v", err)
	}
	if err := ac.Close(); err != nil {
		t.Errorf("UI Automation Close: %v", err)
	}
}
