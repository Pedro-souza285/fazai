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
	runs         chan checkerRun
	count        atomic.Int32
	finished     atomic.Int32
	cancelReport health.Report // returned when ctx ends; empty unless a test needs a late report
}

type checkerRun struct {
	kind  core.AgentKind
	reply chan health.Report
}

func newFakeChecker() *fakeChecker { return &fakeChecker{runs: make(chan checkerRun, 8)} }

func (f *fakeChecker) run(ctx context.Context, kind core.AgentKind) health.Report {
	f.count.Add(1)
	defer f.finished.Add(1)
	run := checkerRun{kind: kind, reply: make(chan health.Report, 1)}
	select {
	case f.runs <- run:
	case <-ctx.Done():
		return f.cancelReport
	}
	select {
	case r := <-run.reply:
		return r
	case <-ctx.Done():
		return f.cancelReport
	}
}

func (f *fakeChecker) nextCall(t *testing.T) checkerRun {
	t.Helper()
	select {
	case r := <-f.runs:
		return r
	case <-time.After(waitFor):
		t.Fatal("no probe run started")
	}
	return checkerRun{}
}

func (f *fakeChecker) next(t *testing.T) chan health.Report {
	t.Helper()
	return f.nextCall(t).reply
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

func updateAgent(t *testing.T, c *Controller, kind core.AgentKind) {
	t.Helper()
	set := c.Settings()
	set.Agent = kind
	if err := c.UpdateSettings(set); err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
}

func TestAgentSwitchPublishesCheckingAndStartsProbe(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	set := h.c.Settings()
	set.Agent = core.AgentCodex

	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- h.c.UpdateSettings(set) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UpdateSettings: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		select {
		case run := <-fc.runs:
			run.reply <- report()
		default:
		}
		t.Fatal("UpdateSettings blocked on the health probe")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("UpdateSettings took %v", d)
	}

	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvHealth })
	if len(evs) != 2 || evs[0].Kind != core.EvSettings || evs[1].Kind != core.EvHealth ||
		evs[1].Health == nil || evs[1].Health.Claude != "Checking Codex…" {
		t.Fatalf("events %v, want settings then checking-codex health", kinds(evs))
	}
	run := fc.nextCall(t)
	if run.kind != core.AgentCodex {
		t.Fatalf("probe kind %q, want codex", run.kind)
	}
	if got := h.c.Status().Health.Claude; got != "Checking Codex…" {
		t.Fatalf("Health.Claude %q while the probe is gated", got)
	}
}

func TestEmptyAgentAndClaudeAliasDoNotRecheck(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	for _, kind := range []core.AgentKind{core.AgentClaude, ""} {
		before := fc.count.Load()
		updateAgent(t, h.c, kind)
		fc.none(t)
		if got := fc.count.Load(); got != before {
			t.Fatalf("empty ⇔ claude started %d probes", got-before)
		}
		evs := h.until(func(e core.Event) bool { return e.Kind == core.EvSettings })
		for _, e := range append(evs, h.quiet(30*time.Millisecond)...) {
			if e.Kind == core.EvHealth {
				t.Fatalf("empty ⇔ claude published health %+v", e.Health)
			}
		}
	}
	if got := h.c.Status().Health.Claude; got != "" {
		t.Fatalf("Health.Claude %q after a normalization-only update", got)
	}
}

func TestAgentHealthDiscardsStaleProbeAcrossABA(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	h.c.Recheck()
	first := fc.nextCall(t)
	if first.kind != core.AgentClaude {
		t.Fatalf("initial probe kind %q, want claude", first.kind)
	}

	// The first claude probe outlives the whole A→B→A round trip. Its kind is current again
	// when it answers, so only its older generation can reject it.
	updateAgent(t, h.c, core.AgentCodex)
	updateAgent(t, h.c, core.AgentClaude)
	fc.none(t) // everything coalesces behind the first probe
	first.reply <- report(
		probeOK(health.Claude),
		probeFailed(health.Hex, "stale Hex failure", ""),
	)
	second := fc.nextCall(t)
	if second.kind != core.AgentClaude {
		t.Fatalf("second probe kind %q, want the latest claude request", second.kind)
	}

	got := h.c.Status().Health
	if got.Claude != "Checking Claude…" || got.Hex != "" {
		t.Fatalf("stale A-B-A report applied: %+v", got)
	}
	second.reply <- report(
		probeFailed(health.Claude, "Claude Code isn't logged in", ""),
		probeOK(health.Hex),
	)
	h.untilHealth(func(hl core.Health) bool {
		return hl.Claude == "Claude Code isn't logged in" && hl.Hex == ""
	})
	if n := fc.count.Load(); n != 2 {
		t.Fatalf("probe runs %d, want the stale first run plus the latest claude run", n)
	}
}

func TestAgentHealthRunsCoalescedProbeForLatestKind(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	h.c.Recheck()
	first := fc.nextCall(t)
	if first.kind != core.AgentClaude {
		t.Fatalf("initial probe kind %q, want claude", first.kind)
	}

	updateAgent(t, h.c, core.AgentCodex)
	fc.none(t) // codex is coalesced behind the claude probe
	first.reply <- report(
		probeOK(health.Claude),
		probeFailed(health.Hex, "stale Hex failure", ""),
	)
	second := fc.nextCall(t)
	if second.kind != core.AgentCodex {
		t.Fatalf("second probe kind %q, want coalesced codex", second.kind)
	}
	if got := h.c.Status().Health; got.Claude != "Checking Codex…" || got.Hex != "" {
		t.Fatalf("stale claude report applied after the switch: %+v", got)
	}

	second.reply <- report(
		probeFailed(health.Claude, "Codex CLI isn't logged in", ""),
		probeOK(health.Hex),
	)
	h.untilHealth(func(hl core.Health) bool {
		return hl.Claude == "Codex CLI isn't logged in" && hl.Hex == ""
	})
	if n := fc.count.Load(); n != 2 {
		t.Fatalf("probe runs %d, want the stale first run plus the coalesced codex run", n)
	}
}

func TestTakeoverHealthUpdateKeepsCheckingAgent(t *testing.T) {
	fc := newFakeChecker()
	h := newHarness(t, withChecker(fc))
	updateAgent(t, h.c, core.AgentCodex)
	h.untilHealth(func(hl core.Health) bool { return hl.Claude == "Checking Codex…" })
	run := fc.nextCall(t) // keep the probe gated, so checking cannot resolve by itself

	h.c.ReportTakeover(takeover.Health{Fault: "the keyboard watcher stopped"})
	got := h.untilHealth(func(hl core.Health) bool { return hl.Takeover == "the keyboard watcher stopped" })
	if got.Claude != "Checking Codex…" {
		t.Fatalf("takeover-only update replaced Health.Claude with %q", got.Claude)
	}
	run.reply <- report(probeOK(health.Claude))
	h.untilHealth(func(hl core.Health) bool { return hl.Claude == "" })
}

func TestAgentHealthCloseSuppressesPendingProbe(t *testing.T) {
	fc := newFakeChecker()
	// Close cancels the probe before it finishes waiting. The checker still returns a real
	// report, as a slow CLI can after its context ends; it must be discarded whole.
	fc.cancelReport = report(
		probeOK(health.Claude),
		probeFailed(health.Hex, "late close Hex failure", ""),
	)
	h := newHarness(t, withChecker(fc))
	updateAgent(t, h.c, core.AgentCodex)
	h.untilHealth(func(hl core.Health) bool { return hl.Claude == "Checking Codex…" })
	_ = fc.nextCall(t)
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := h.c.Status().Health; got.Claude != "Checking Codex…" || got.Hex != "" {
		t.Fatalf("late report applied during Close: %+v", got)
	}
	if finished, started := fc.finished.Load(), fc.count.Load(); started != 1 || finished != 1 {
		t.Fatalf("%d of %d probe runs finished during Close, want the one gated run", finished, started)
	}
	h.c.Recheck()
	fc.none(t)
	for _, e := range h.quiet(50 * time.Millisecond) {
		if e.Kind == core.EvHealth {
			t.Fatalf("health event after Close %+v", e.Health)
		}
	}
	h.c.mu.Lock()
	running := h.c.hp.running
	h.c.mu.Unlock()
	if running {
		t.Fatal("the probe worker is still tracked after Close")
	}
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
