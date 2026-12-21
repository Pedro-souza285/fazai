package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/health"
)

// closeLog records the order in which the core closes what it owns.
type closeLog struct {
	mu    sync.Mutex
	order []string
}

func (l *closeLog) add(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.order = append(l.order, name)
}

func (l *closeLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.order...)
}

// closableScreen stands in for win32.Screen, whose Close releases DXGI duplications.
type closableScreen struct {
	*fakedesk.Screen
	log      *closeLog
	closes   atomic.Int32
	closeErr error
}

func (s *closableScreen) Close() error {
	s.closes.Add(1)
	if s.log != nil {
		s.log.add("screen")
	}
	return s.closeErr
}

// orderedA11y stands in for uia.Backend, whose Close ends the UI Automation worker.
type orderedA11y struct {
	*fakedesk.A11y
	log    *closeLog
	closes atomic.Int32
}

func (a *orderedA11y) Close() error {
	a.closes.Add(1)
	a.log.add("a11y")
	return nil
}

func closeTestDeps() coreDeps {
	return coreDeps{
		Settings: core.DefaultSettings(), Screen: &fakedesk.Screen{}, Input: &fakedesk.Input{},
		Windows: fakedesk.NewWindows(), Voice: (&fakeVoice{}).start,
		NewAgent: (&fakeClaude{}).New, Watcher: newFakeWatcher(),
	}
}

// The core owns a closable screen like a closable A11y: closed once, after the controller and
// before the accessibility backend, and never while the core is alive.
func TestBuildCoreOwnsAndClosesAClosableScreen(t *testing.T) {
	log := &closeLog{}
	s := &closableScreen{Screen: &fakedesk.Screen{}, log: log}
	a := &orderedA11y{A11y: &fakedesk.A11y{}, log: log}
	d := closeTestDeps()
	d.Screen, d.A11y = s, a
	c, err := buildCore(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if n := s.closes.Load(); n != 0 {
		t.Fatalf("the screen was closed %d time(s) while the core is alive", n)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if n := s.closes.Load(); n != 1 {
		t.Errorf("the screen was closed %d time(s), want exactly once", n)
	}
	if got := strings.Join(log.get(), ","); got != "screen,a11y" {
		t.Errorf("close order %q, want screen before the accessibility backend", got)
	}
}

func TestBuildCoreClosesScreenWhenConstructionFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*coreDeps)
	}{
		{"no watcher", func(d *coreDeps) { d.Watcher = nil }},
		{"invalid settings", func(d *coreDeps) { d.Settings.Approvals = "sometimes" }},
		{"no agent factory", func(d *coreDeps) { d.NewAgent = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &closeLog{}
			s := &closableScreen{Screen: &fakedesk.Screen{}, log: log}
			a := &orderedA11y{A11y: &fakedesk.A11y{}, log: log}
			d := closeTestDeps()
			d.Screen, d.A11y = s, a
			tc.mod(&d)
			if _, err := buildCore(context.Background(), d); err == nil {
				t.Fatal("construction succeeded")
			}
			if n := s.closes.Load(); n != 1 {
				t.Errorf("the screen was closed %d time(s) after a failed build, want 1", n)
			}
			if n := a.closes.Load(); n != 1 {
				t.Errorf("the accessibility backend was closed %d time(s) after a failed build, want 1", n)
			}
		})
	}
}

// A screen close failure is reported next to the build error, not instead of it.
func TestBuildCoreReportsScreenCloseFailureWithTheBuildError(t *testing.T) {
	closeErr := errors.New("duplication stuck")
	s := &closableScreen{Screen: &fakedesk.Screen{}, closeErr: closeErr}
	d := closeTestDeps()
	d.Screen = s
	d.Watcher = nil
	_, err := buildCore(context.Background(), d)
	if err == nil || !strings.Contains(err.Error(), "watcher") {
		t.Fatalf("err = %v, want the build error", err)
	}
	if !errors.Is(err, closeErr) || !strings.Contains(err.Error(), "closing screen capture after construction failure") {
		t.Errorf("err = %v, want the close failure joined with context", err)
	}
}

// Close reports a failing screen close, still closes the accessibility backend, and closes each
// only once.
func TestCoreCloseReportsScreenCloseFailure(t *testing.T) {
	closeErr := errors.New("duplication stuck")
	log := &closeLog{}
	s := &closableScreen{Screen: &fakedesk.Screen{}, log: log, closeErr: closeErr}
	a := &orderedA11y{A11y: &fakedesk.A11y{}, log: log}
	d := closeTestDeps()
	d.Screen, d.A11y = s, a
	c, err := buildCore(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Close()
	if !errors.Is(err, closeErr) || !strings.Contains(err.Error(), "closing screen capture") {
		t.Errorf("Close = %v, want the screen's close error with context", err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("second Close = %v, want nil", err)
	}
	if s.closes.Load() != 1 || a.closes.Load() != 1 {
		t.Errorf("closes: screen %d, a11y %d, want 1 each", s.closes.Load(), a.closes.Load())
	}
}

// A plain screen (Wayland's has no Close) is not required to be closable.
func TestBuildCoreAcceptsAScreenWithoutClose(t *testing.T) {
	c, err := buildCore(context.Background(), closeTestDeps())
	if err != nil {
		t.Fatal(err)
	}
	if c.screen != nil {
		t.Fatalf("a screen without Close was recorded as owned: %T", c.screen)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// The daemon's probe set is doctor's minus takeover and browser, with the platform's desktop
// probes: every other check is covered, by exactly one probe.
func TestDaemonCheckerCoversDesktopChecks(t *testing.T) {
	seen := map[health.Check]int{}
	for _, p := range daemonChecker(core.AgentClaude).Probes {
		for _, c := range p.Checks {
			seen[c]++
		}
	}
	for _, c := range []health.Check{health.Claude, health.Hex, health.Input, health.Capture, health.A11y} {
		if seen[c] != 1 {
			t.Errorf("the daemon covers %s %d time(s), want once", c, seen[c])
		}
	}
	for _, c := range []health.Check{health.Takeover, health.Browser} {
		if seen[c] != 0 {
			t.Errorf("the daemon probes %s, which it reports live", c)
		}
	}
}

// Doctor covers every desktop check exactly once on each platform.
func TestDoctorCheckerCoversEachCheckOnce(t *testing.T) {
	seen := map[health.Check]int{}
	for _, p := range doctorChecker(core.DefaultSettings(), failingWatcher{}).Probes {
		for _, c := range p.Checks {
			seen[c]++
		}
	}
	for _, c := range []health.Check{health.Claude, health.Hex, health.Takeover, health.Input, health.Capture, health.A11y, health.Browser} {
		if seen[c] != 1 {
			t.Errorf("doctor covers %s %d time(s), want once", c, seen[c])
		}
	}
}
