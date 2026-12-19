package orchestrator

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

// fakeChecker hands each probe run to the test, which answers it with a report.
type fakeChecker struct {
	runs  chan chan health.Report
	count atomic.Int32
}

func newFakeChecker() *fakeChecker { return &fakeChecker{runs: make(chan chan health.Report, 8)} }

func (f *fakeChecker) run(ctx context.Context) health.Report {
	f.count.Add(1)
	reply := make(chan health.Report, 1)
	f.runs <- reply
	select {
	case r := <-reply:
		return r
	case <-ctx.Done():
		return health.Report{}
	}
}

func (f *fakeChecker) next(t *testing.T) chan health.Report {
	t.Helper()
	select {
	case r := <-f.runs:
		return r
	case <-time.After(waitFor):
		t.Fatal("no probe run started")
	}
	return nil
}

func (f *fakeChecker) none(t *testing.T) {
	t.Helper()
	select {
	case <-f.runs:
		t.Fatal("unexpected probe run")
	case <-time.After(30 * time.Millisecond):
	}
}

func withChecker(f *fakeChecker) option {
	return withDeps(func(d *Dependencies) { d.CheckHealth = f.run })
}

func probeFailed(c health.Check, summary, fix string) health.Result {
	return health.Result{Check: c, Required: true, Status: health.Failed, Summary: summary, Fix: fix}
}

func probeOK(c health.Check) health.Result {
	return health.Result{Check: c, Required: true, Status: health.OK, Summary: "fine"}
}

func report(rs ...health.Result) health.Report { return health.Report{Results: rs} }

func (h *harness) untilHealth(pred func(core.Health) bool) core.Health {
	h.t.Helper()
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvHealth && pred(*e.Health) })
	return *evs[len(evs)-1].Health
}

func TestHealthRunStartsFirstProbe(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	fc.none(t) // New probes nothing
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.c.Run(ctx) }()
	fc.next(t) <- report(probeFailed(health.Hex, "Hex isn't running", "Start Hex"), probeOK(health.Claude))
	got := h.untilHealth(func(hl core.Health) bool { return hl.Hex != "" })
	if got.Hex != "Hex isn't running. Start Hex" || got.Claude != "" {
		t.Fatalf("health %+v", got)
	}
	if h.c.Status().Health != got {
		t.Fatalf("Status health %+v, want %+v", h.c.Status().Health, got)
	}
}

func TestHealthRecheckCoalesces(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	h.c.Recheck()
	first := fc.next(t)
	start := time.Now()
	for range 5 {
		h.c.Recheck() // while the probe runs: one more run, not five
	}
	h.c.Status()
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("Recheck blocked on the probe for %v", d)
	}
	fc.none(t)
	first <- report(probeFailed(health.Claude, "Claude Code isn't logged in", "Run claude and log in"))
	h.untilHealth(func(hl core.Health) bool { return hl.Claude != "" })
	fc.next(t) <- report(probeOK(health.Claude))
	h.untilHealth(func(hl core.Health) bool { return hl.Claude == "" })
	fc.none(t)
	if n := fc.count.Load(); n != 2 {
		t.Fatalf("probe runs %d, want 2", n)
	}
	// Idle again: the next Recheck starts a fresh run.
	h.c.Recheck()
	fc.next(t) <- report()
	h.untilKind(core.EvHealth)
}

func TestHealthLiveTakeoverWins(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	h.c.Recheck()
	reply := fc.next(t)
	// The watcher fails while the probe runs; the probe, which only saw group membership,
	// must not paper over it.
	h.c.ReportTakeover(takeover.Health{Fault: "The keyboard watcher stopped"})
	h.untilHealth(func(hl core.Health) bool { return hl.Takeover != "" })
	reply <- report(probeOK(health.Takeover), probeFailed(health.Claude, "Claude Code isn't installed", ""))
	got := h.untilHealth(func(hl core.Health) bool { return hl.Claude != "" })
	if got.Takeover != "The keyboard watcher stopped" || got.Claude != "Claude Code isn't installed" {
		t.Fatalf("health %+v", got)
	}
	// And a probe's takeover failure doesn't override a healthy watcher.
	h.c.ReportTakeover(takeover.Health{Alive: true, Keyboard: true, Pointer: true})
	h.untilHealth(func(hl core.Health) bool { return hl.Takeover == "" })
	h.c.Recheck()
	fc.next(t) <- report(probeFailed(health.Takeover, "You're not in the input group", "Add yourself to it"))
	h.untilKind(core.EvHealth)
	if st := h.c.Status().Health; st.Takeover != "" || st.Claude != "Claude Code isn't installed" {
		t.Fatalf("health %+v", st)
	}
}

func TestHealthReleaseFailureOwnsInput(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	h.c.Recheck()
	fc.next(t) <- report(probeFailed(health.Input, "No virtual keyboard", "Use niri or sway"))
	probeText := "No virtual keyboard. Use niri or sway"
	h.untilHealth(func(hl core.Health) bool { return hl.Input == probeText })

	// A failed ReleaseAll takes Input over.
	h.input.setErr(errBoom)
	a, _ := h.startTurn("one")
	if r := h.result(h.call(a, "r1", "click")); r.res.IsError {
		t.Fatalf("click %+v", r)
	}
	h.c.Cancel()
	relText := h.untilHealth(func(hl core.Health) bool { return hl.Input != probeText }).Input
	if relText == "" {
		t.Fatal("release failure not in Health.Input")
	}

	// A probe finishing now keeps the release failure, but remembers its own view.
	h.c.Recheck()
	fc.next(t) <- report(probeFailed(health.Input, "No virtual pointer", "Use niri or sway"))
	h.untilKind(core.EvHealth)
	if got := h.c.Status().Health.Input; got != relText {
		t.Fatalf("Input %q, want the release failure %q", got, relText)
	}

	// Once a release succeeds, Input shows the last probe's result again.
	h.input.setErr(nil)
	h.c.Submit("two") // retries the release
	got := h.untilHealth(func(hl core.Health) bool { return hl.Input != relText })
	if got.Input != "No virtual pointer. Use niri or sway" {
		t.Fatalf("Input after the release %q", got.Input)
	}
}

func TestHealthNoEventsAfterClose(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	h.c.Recheck()
	fc.next(t) // never answered: Close cancels it
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	h.c.Recheck()
	fc.none(t)
	for _, e := range h.quiet(50 * time.Millisecond) {
		if e.Kind == core.EvHealth {
			t.Fatalf("health event after Close %+v", e.Health)
		}
	}
}

func TestHealthWithoutChecker(t *testing.T) {
	h := newHarness(t)
	start := time.Now()
	h.c.Recheck()
	h.untilKind(core.EvHealth) // published at once, as before
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("Recheck was slow without probes")
	}
}
