package orchestrator

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/health"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// fakeBrowserStatus is the cheap live hook the daemon's bridge provides.
type fakeBrowserStatus struct {
	mu     sync.Mutex
	status string
}

func (f *fakeBrowserStatus) get() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeBrowserStatus) set(status string) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

func withBrowserStatus(f *fakeBrowserStatus) option {
	return withDeps(func(d *Dependencies) { d.BrowserStatus = f.get })
}

func TestBrowserHealthNilHookDefaultsDisconnected(t *testing.T) {
	h := newHarness(t)
	if got := h.c.Status().Health.Browser; got != browserDisconnectedStatus {
		t.Fatalf("initial Browser health %q, want disconnected", got)
	}
	for _, e := range h.quiet(30 * time.Millisecond) {
		if e.Kind == core.EvHealth {
			t.Fatalf("browser initialization published health %+v", e.Health)
		}
	}
}

func TestBrowserHealthInitializesAndRefreshesOnRecheck(t *testing.T) {
	bs := &fakeBrowserStatus{status: browserDisconnectedStatus}
	h := newHarness(t, withBrowserStatus(bs))
	if got := h.c.Status().Health.Browser; got != browserDisconnectedStatus {
		t.Fatalf("initial Browser health %q", got)
	}

	bs.set("")
	h.c.Recheck()
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Browser == "" })
	if len(evs) != 1 {
		t.Fatalf("browser connect published %d events, want exactly one", len(evs))
	}
	for _, e := range h.quiet(30 * time.Millisecond) {
		if e.Kind == core.EvHealth {
			t.Fatalf("duplicate browser connect health %+v", e.Health)
		}
	}

	// A different disconnected reason is still a real health change even though the connection
	// boolean did not change.
	bs.set("browser bridge is closed")
	h.c.Recheck()
	evs = h.until(func(e core.Event) bool {
		return e.Kind == core.EvHealth && e.Health.Browser == "browser bridge is closed"
	})
	if len(evs) != 1 {
		t.Fatalf("browser reason change published %d events, want exactly one", len(evs))
	}
}

func TestBrowserHealthRunTickRefreshes(t *testing.T) {
	bs := &fakeBrowserStatus{status: browserDisconnectedStatus}
	h := newHarness(t, withBrowserStatus(bs), withDeps(func(d *Dependencies) {
		d.Timing.HealthTick = 10 * time.Millisecond
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = h.c.Run(ctx) }()

	bs.set("")
	got := h.untilHealth(func(hl core.Health) bool { return hl.Browser == "" })
	if got.Takeover != "" {
		t.Fatalf("browser refresh clobbered live takeover health %+v", got)
	}
}

func TestBrowserHealthProbeReportDoesNotClobberLiveStatus(t *testing.T) {
	bs := &fakeBrowserStatus{status: browserDisconnectedStatus}
	fc := newFakeChecker()
	h := newHarness(t, withBrowserStatus(bs), withChecker(fc))
	bs.set("")
	h.c.Recheck()
	h.untilHealth(func(hl core.Health) bool { return hl.Browser == "" })
	run := fc.nextCall(t)
	run.reply <- report(
		probeOK(health.Claude),
		health.Result{Check: health.Browser, Status: health.Failed, Summary: "a probe must not own the live bridge"},
	)
	got := h.untilHealth(func(hl core.Health) bool { return hl.Claude == "" })
	if got.Browser != "" {
		t.Fatalf("probe report replaced live Browser health with %q", got.Browser)
	}
}

func TestBrowserPromptConnectedWhenStatusIsEmpty(t *testing.T) {
	bs := &fakeBrowserStatus{}
	h := newHarness(t, withBrowserStatus(bs))
	a := h.runTurn(nil, "one", "first")
	if a.opts.PromptSuffix != tools.BrowserGuidance(true) {
		t.Fatalf("prompt suffix = %q, want BrowserGuidance(true) verbatim", a.opts.PromptSuffix)
	}
}

func TestBrowserBooleanUnchangedAcrossReasonsKeepsWarmSession(t *testing.T) {
	bs := &fakeBrowserStatus{status: "Browser extension is not connected"}
	h := newHarness(t, withBrowserStatus(bs))
	a := h.runTurn(nil, "one", "first")
	if a.opts.PromptSuffix != tools.BrowserGuidance(false) {
		t.Fatalf("initial prompt suffix is not disconnected guidance")
	}
	bs.set("browser bridge is closed")
	h.c.Recheck()
	h.untilHealth(func(hl core.Health) bool { return hl.Browser == "browser bridge is closed" })

	h.runTurn(a, "two", "second")
	h.noAgent()
	if a.closes.Load() != 0 {
		t.Fatal("a disconnected reason change closed the warm session even though the boolean did not change")
	}
}

func TestBrowserBooleanChangeReplacesSessionWithContinuityAndNoReplay(t *testing.T) {
	bs := &fakeBrowserStatus{status: browserDisconnectedStatus}
	h := newHarness(t, withBrowserStatus(bs))
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if r := h.result(h.call(a, "r1", "click")); r.err != nil || r.res.IsError {
		t.Fatalf("click %+v", r)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	bs.set("") // connected before the next turn: the system prompt must change with it
	h.c.Submit("two")
	b := h.nextAgent()
	if b == a || b.opts.SessionCapability == a.opts.SessionCapability {
		t.Fatal("the browser boolean change reused the warm process or capability")
	}
	if b.opts.PromptSuffix != tools.BrowserGuidance(true) {
		t.Fatalf("replacement prompt suffix = %q, want connected guidance", b.opts.PromptSuffix)
	}
	var cont []string
	for _, e := range b.opts.Continuity {
		cont = append(cont, string(e.Role)+":"+e.Text)
	}
	want := "user:one|step:Doing click (ok): exact click detail|assistant:first"
	if strings.Join(cont, "|") != want {
		t.Fatalf("continuity\n got %s\nwant %s", strings.Join(cont, "|"), want)
	}
	if r := h.result(h.call(a, "r1", "click")); r.err != ErrUnauthorized {
		t.Fatalf("replayed effected browser-transition tool call: %+v", r)
	}
	h.wantEffects("click")
	ft2 := h.nextTurn(b)
	if ft2.text != "two" {
		t.Fatalf("turn %q", ft2.text)
	}
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestBrowserDisconnectBeforeNextTurnReplacesSession(t *testing.T) {
	bs := &fakeBrowserStatus{} // empty: connected
	h := newHarness(t, withBrowserStatus(bs))
	a := h.runTurn(nil, "one", "first")
	if a.opts.PromptSuffix != tools.BrowserGuidance(true) {
		t.Fatalf("initial prompt suffix is not connected guidance")
	}
	bs.set(browserDisconnectedStatus)

	h.c.Submit("two")
	b := h.nextAgent()
	if b == a || b.opts.PromptSuffix != tools.BrowserGuidance(false) {
		t.Fatalf("disconnect replacement same %v suffix %q", b == a, b.opts.PromptSuffix)
	}
	if len(b.opts.Continuity) != 2 || b.opts.Continuity[0].Text != "one" || b.opts.Continuity[1].Text != "first" {
		t.Fatalf("disconnect continuity %+v", b.opts.Continuity)
	}
	ft := h.nextTurn(b)
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestBrowserBooleanChangeDuringTurnPreservesActiveCapability(t *testing.T) {
	bs := &fakeBrowserStatus{status: browserDisconnectedStatus}
	h := newHarness(t, withBrowserStatus(bs))
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)

	bs.set("")
	h.c.Recheck() // what Run's tick does: Health moves at once, the active process does not
	h.untilHealth(func(hl core.Health) bool { return hl.Browser == "" })
	h.noAgent()
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != nil || r.res.IsError {
		t.Fatalf("active capability after the browser boolean change: %+v", r)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	h.c.Submit("two")
	b := h.nextAgent()
	if b == a || b.opts.PromptSuffix != tools.BrowserGuidance(true) {
		t.Fatalf("next-turn process same %v suffix %q", b == a, b.opts.PromptSuffix)
	}
	if r := h.result(h.call(a, "r2", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("old capability after the normal replacement: %+v", r)
	}
	ft2 := h.nextTurn(b)
	h.finish(ft2, agent.Result{}, nil)
	h.untilState(core.StateDone)
}
