package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

var healthy = takeover.Health{Alive: true, Keyboard: true, Pointer: true}

func TestTakeoverPauseAndResume(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("click", block, false)
	a, ft := h.startTurn("do it")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.untilKind(core.EvStepStarted)
	resets := h.tools.resetCount()

	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	if r := h.result(out); r.err != nil || !r.res.IsError || text(r.res) != "The user took over the mouse/keyboard; the action was not performed. Stop and wait." {
		t.Fatalf("in-flight call %+v", r)
	}
	evs := h.untilKind(core.EvStepFinished)
	if evs.Step.Status != core.StepFailed || evs.Step.Error != "Stopped: you took over" {
		t.Fatalf("step %+v", evs.Step)
	}
	if st := h.c.Status(); st.State != core.StatePaused {
		t.Fatalf("state %s", st.State)
	}
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
	if h.tools.resetCount() <= resets {
		t.Fatal("grounding not reset on pause")
	}
	h.wantEffects()

	// Every later call fails at once, acting or not; more input is ignored.
	if r := h.result(h.call(a, "r2", "screenshot")); text(r.res) != PausedText {
		t.Fatalf("call while paused %+v", r)
	}
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Key})
	// Claude reacts and ends its Turn: the turn stays paused.
	h.emit(ft, agent.AssistantText{ID: "w", Text: "Okay, waiting."})
	h.finish(ft, agent.Result{CostUSD: 0.1}, nil)
	h.turnReturned(ft)
	if got := seq(h.quiet(30 * time.Millisecond)); got != "assistant_message" {
		t.Fatalf("events while paused: %s", got)
	}
	if h.c.Status().State != core.StatePaused {
		t.Fatal("left paused when Claude finished")
	}

	h.tools.setBlock("click", nil, false)
	resets = h.tools.resetCount()
	h.c.Resume()
	h.untilState(core.StateThinking)
	ft2 := h.nextTurn(a)
	if ft2.text != "The user is done; continue the task if it still makes sense: do it" {
		t.Fatalf("follow-up %q", ft2.text)
	}
	if h.tools.resetCount() <= resets {
		t.Fatal("grounding not reset on resume")
	}
	if r := h.result(h.call(a, "r3", "click")); r.res.IsError {
		t.Fatalf("call after resume %+v", r)
	}
	h.emit(ft2, agent.AssistantText{ID: "d", Text: "Done."})
	h.finish(ft2, agent.Result{CostUSD: 0.2}, nil)
	evs2 := h.untilState(core.StateDone)
	if strings.Contains(seq(evs2), "user_message") || strings.Count(seq(evs2), "turn_done") != 1 {
		t.Fatalf("events %s", seq(evs2))
	}
	for _, e := range evs2 {
		if e.Kind == core.EvTurnDone && (e.Turn != 1 || e.Usage.Steps != 2 || e.Usage.CostUSD < 0.29) {
			t.Fatalf("usage %+v turn %d", e.Usage, e.Turn)
		}
	}
	users := 0
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role == core.RoleUser {
			users++
		}
	}
	if users != 1 {
		t.Fatalf("%d user messages; the follow-up must be agent-only", users)
	}
	h.wantEffects("click")
}

// A desktop call that ignores cancellation must not hold the MCP reply after a pause, and the
// resumed turn must wait for it to end and for the release before Claude continues.
func TestPauseDoesNotWaitForNoncooperativeCalls(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		h := newHarness(t)
		block := make(chan struct{})
		h.tools.setBlock("click", block, true)
		a, ft := h.startTurn("do it")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Click})
		if r := h.result(out); text(r.res) != PausedText {
			t.Fatalf("call %+v", r)
		}
		h.c.Resume()
		h.untilState(core.StateThinking)
		h.noTurn(a, 30*time.Millisecond)
		if h.input.count() != 0 || ft.ctx.Err() != nil {
			t.Fatal("released or interrupted before the effect ended")
		}
		close(block)
		ft2 := h.nextTurn(a)
		if !strings.HasPrefix(ft2.text, followUpPrefix) || h.input.count() != 1 {
			t.Fatalf("follow-up %q after %d releases", ft2.text, h.input.count())
		}
		h.turnReturned(ft)
	})
	t.Run("prepare", func(t *testing.T) {
		h := newHarness(t)
		gate := make(chan struct{})
		h.tools.prepGate, h.tools.prepIgnore = gate, true
		a, _ := h.startTurn("do it")
		out := h.call(a, "r1", "click")
		<-h.tools.preps
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		if r := h.result(out); text(r.res) != PausedText {
			t.Fatalf("call %+v", r)
		}
		h.c.Resume()
		h.noTurn(a, 30*time.Millisecond)
		h.tools.mu.Lock()
		h.tools.prepGate = nil
		h.tools.mu.Unlock()
		close(gate)
		if ft2 := h.nextTurn(a); !strings.HasPrefix(ft2.text, followUpPrefix) {
			t.Fatalf("follow-up %q", ft2.text)
		}
		h.wantEffects() // prepared after the pause: never run
	})
}

func TestResumeWaitsForOriginalTurn(t *testing.T) {
	h := newHarness(t)
	hold := make(chan struct{})
	h.agentHook = func(a *fakeAgent) { a.hold = hold }
	a, ft := h.startTurn("do it")
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	h.untilState(core.StatePaused)
	if ft.ctx.Err() != nil {
		t.Fatal("pause interrupted Claude")
	}
	h.c.Resume()
	eventually(t, "original turn interrupted", func() bool { return ft.ctx.Err() != nil })
	h.noTurn(a, 30*time.Millisecond)
	close(hold)
	h.turnReturned(ft)
	if ft2 := h.nextTurn(a); !strings.HasPrefix(ft2.text, followUpPrefix) {
		t.Fatalf("follow-up %q", ft2.text)
	}
}

func TestResumeNeedsHealthyWatcherAndRelease(t *testing.T) {
	t.Run("watcher", func(t *testing.T) {
		h := newHarness(t)
		a, _ := h.startTurn("do it")
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		h.untilState(core.StatePaused)
		h.c.ReportTakeover(takeover.Health{Alive: false})
		h.c.Resume()
		h.until(func(e core.Event) bool {
			return e.Kind == core.EvNotice && strings.Contains(e.Text, "can't continue safely")
		})
		if h.c.Status().State != core.StatePaused {
			t.Fatalf("state %s", h.c.Status().State)
		}
		h.noTurn(a, 30*time.Millisecond)
		h.c.ReportTakeover(healthy)
		h.c.Resume()
		h.nextTurn(a)
	})
	t.Run("release", func(t *testing.T) {
		h := newHarness(t)
		h.input.setErr(errBoom)
		a, _ := h.startTurn("do it")
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		hv := h.until(func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Input != "" })
		if strings.Contains(hv[len(hv)-1].Health.Input, "boom") {
			t.Fatal("raw diagnostics in health")
		}
		h.c.Resume()
		evs := h.untilState(core.StatePaused)
		if !strings.Contains(evs[len(evs)-1].Text, "Couldn't release") {
			t.Fatalf("paused reason %q", evs[len(evs)-1].Text)
		}
		h.noTurn(a, 30*time.Millisecond)
		h.input.setErr(nil)
		h.c.Resume()
		h.until(func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Input == "" })
		h.nextTurn(a)
	})
}

func TestEscapeCancels(t *testing.T) {
	t.Run("paused", func(t *testing.T) {
		h := newHarness(t)
		_, ft := h.startTurn("do it")
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		h.untilState(core.StatePaused)
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Escape})
		evs := h.untilState(core.StateIdle)
		if seq(evs) != "turn_done state:idle" || !evs[0].Usage.Cancelled {
			t.Fatalf("events %s", seq(evs))
		}
		h.turnReturned(ft)
		h.c.Resume() // nothing to resume
		if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
			t.Fatalf("events %v", kinds(q))
		}
	})
	t.Run("waiting", func(t *testing.T) {
		h := newHarness(t)
		a, _ := h.startTurn("send it")
		out := h.call(a, "r1", "send")
		ap := h.untilKind(core.EvApprovalRequested).Approval
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Escape})
		evs := h.untilState(core.StateIdle)
		if seq(evs) != "approval_resolved turn_done state:idle" || evs[0].Approval.Outcome != core.ApprovalDenied {
			t.Fatalf("events %s", seq(evs))
		}
		if r := h.result(out); text(r.res) != cancelledText {
			t.Fatalf("call %+v", r)
		}
		h.c.Answer(ap.ID, true) // stale
		h.wantEffects()
		if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
			t.Fatalf("events %v", kinds(q))
		}
	})
	t.Run("idle", func(t *testing.T) {
		h := newHarness(t)
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Escape})
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
			t.Fatalf("events %v", kinds(q))
		}
	})
}

func TestInputIgnoredWhileWaitingForApproval(t *testing.T) {
	h := newHarness(t)
	a, _ := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	ap := h.untilKind(core.EvApprovalRequested).Approval
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Click}) // the user clicking Allow
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("events %v", kinds(q))
	}
	h.c.Answer(ap.ID, true)
	if r := h.result(out); r.res.IsError {
		t.Fatalf("call %+v", r)
	}
	h.wantEffects("send")
}

func TestWatcherRequiredBeforeActing(t *testing.T) {
	h := newHarness(t, noWatcher)
	if got := h.c.Status().Health.Takeover; got != "Takeover detection hasn't started yet" {
		t.Fatalf("initial health %q", got)
	}
	a, _ := h.startTurn("q")
	if r := h.result(h.call(a, "r1", "click")); text(r.res) != watcherDownText {
		t.Fatalf("click without watcher %+v", r)
	}
	if r := h.result(h.call(a, "r2", "screenshot")); r.res.IsError {
		t.Fatalf("screenshot %+v", r)
	}
	h.wantEffects("screenshot")
	h.c.ReportTakeover(healthy)
	if e := h.untilKind(core.EvHealth); e.Health.Takeover != "" {
		t.Fatalf("health %+v", e.Health)
	}
	if r := h.result(h.call(a, "r3", "click")); r.res.IsError {
		t.Fatalf("click with watcher %+v", r)
	}
	h.wantEffects("screenshot", "click")
}

func TestWatcherFailureStopsActing(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("click", block, false)
	a, _ := h.startTurn("q")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.untilKind(core.EvStepStarted)
	h.c.ReportTakeover(takeover.Health{Alive: true, Keyboard: false, Pointer: true})
	if r := h.result(out); text(r.res) != errUnhealthy.text {
		t.Fatalf("running call %+v", r)
	}
	evs := h.untilState(core.StateThinking)
	if seq(evs) != "notice step_finished:failed state:thinking" {
		t.Fatalf("events %s", seq(evs))
	}
	// The raw stream starts with the health change, then the notice (seq hides health).
	if evs[0].Kind != core.EvHealth || evs[0].Health.Takeover != "Can't read the keyboard; add yourself to the input group" {
		t.Fatalf("first event %+v", evs[0])
	}
	if evs[1].Kind != core.EvNotice || !strings.HasPrefix(evs[1].Text, evs[0].Health.Takeover+";") {
		t.Fatalf("notice %+v", evs[1])
	}
	if h.c.Status().Health.Takeover == "" {
		t.Fatal("health not updated")
	}
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
	if r := h.result(h.call(a, "r2", "click")); text(r.res) != watcherDownText {
		t.Fatalf("new call %+v", r)
	}
	h.wantEffects()
}

func TestWatcherFailureDeniesPendingApproval(t *testing.T) {
	h := newHarness(t)
	a, _ := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	h.untilKind(core.EvApprovalRequested)
	h.c.ReportTakeover(takeover.Health{Alive: false})
	if r := h.result(out); text(r.res) != errUnhealthy.text {
		t.Fatalf("call %+v", r)
	}
	evs := h.untilState(core.StateThinking)
	if !strings.Contains(seq(evs), "approval_resolved step_finished:denied") {
		t.Fatalf("events %s", seq(evs))
	}
	h.wantEffects()
}

func TestWatcherHeartbeatExpiry(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Dependencies) {
		d.Timing.TakeoverStale = 50 * time.Millisecond
		d.Timing.HealthTick = 5 * time.Millisecond
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.c.Run(ctx) }()
	a, _ := h.startTurn("q")
	eventually(t, "heartbeat expiry", func() bool {
		return h.c.Status().Health.Takeover == "Takeover detection stopped responding"
	})
	if r := h.result(h.call(a, "r1", "click")); text(r.res) != watcherDownText {
		t.Fatalf("click after expiry %+v", r)
	}
	h.wantEffects()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTakeoverOptOut(t *testing.T) {
	t.Run("notice once", func(t *testing.T) {
		h := newHarness(t, noWatcher, withSettings(func(s *core.Settings) { s.NeedTakeover = false }))
		a, _ := h.startTurn("q")
		for _, id := range []string{"r1", "r2"} {
			if r := h.result(h.call(a, id, "click")); r.res.IsError {
				t.Fatalf("click %+v", r)
			}
		}
		evs := h.quiet(30 * time.Millisecond)
		notices := 0
		for _, e := range evs {
			if e.Kind == core.EvNotice && e.Text == noWatchNotice {
				notices++
			}
		}
		if notices != 1 {
			t.Fatalf("%d notices in %s", notices, seq(evs))
		}
		h.wantEffects("click", "click")
	})
	t.Run("unhealthy keeps going", func(t *testing.T) {
		h := newHarness(t, withSettings(func(s *core.Settings) { s.NeedTakeover = false }))
		block := make(chan struct{})
		h.tools.setBlock("click", block, false)
		a, _ := h.startTurn("q")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		h.c.ReportTakeover(takeover.Health{Alive: false})
		n := h.untilKind(core.EvNotice)
		if !strings.Contains(n.Text, "isn't required") {
			t.Fatalf("notice %q", n.Text)
		}
		close(block)
		if r := h.result(out); r.res.IsError {
			t.Fatalf("call %+v", r)
		}
		h.wantEffects("click")
	})
	t.Run("requiring it again stops acting", func(t *testing.T) {
		h := newHarness(t, noWatcher, withSettings(func(s *core.Settings) { s.NeedTakeover = false }))
		block := make(chan struct{})
		defer close(block)
		h.tools.setBlock("click", block, false)
		a, _ := h.startTurn("q")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		set := h.c.Settings()
		set.NeedTakeover = true
		if err := h.c.UpdateSettings(set); err != nil {
			t.Fatal(err)
		}
		if r := h.result(out); text(r.res) != errUnhealthy.text {
			t.Fatalf("call %+v", r)
		}
		eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
		h.wantEffects()
	})
}

func TestReleaseFailureGatesActing(t *testing.T) {
	h := newHarness(t)
	h.input.setErr(errBoom)
	block := make(chan struct{})
	h.tools.setBlock("click", block, false)
	a, _ := h.startTurn("one")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.c.Cancel()
	h.result(out)
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvNotice })
	if h.c.Status().Health.Input == "" || !strings.Contains(evs[len(evs)-1].Text, "Couldn't release") {
		t.Fatalf("release failure not surfaced: %s", seq(evs))
	}
	h.tools.setBlock("click", nil, false)

	h.c.Submit("two") // retries the release, which fails again
	h.nextTurn(a)
	h.untilState(core.StateThinking)
	if r := h.result(h.call(a, "r2", "click")); text(r.res) != releaseText {
		t.Fatalf("click while release failed %+v", r)
	}
	h.wantEffects()
	h.input.setErr(nil)
	h.c.Cancel()
	h.untilState(core.StateIdle)

	h.c.Submit("three") // the retry succeeds
	h.nextTurn(a)
	h.until(func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Input == "" })
	if r := h.result(h.call(a, "r3", "click")); r.res.IsError {
		t.Fatalf("click after release %+v", r)
	}
	h.wantEffects("click")
	close(block)
}

// Releases run strictly in order: the cancel's release waits for the pause's, and the next
// turn's first input waits for both.
func TestReleasesAreSerialized(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Dependencies) { d.Timing.CleanupTimeout = waitFor }))
	h.holdReleases()
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("click", block, false)
	a, _ := h.startTurn("one")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	if r := h.result(out); text(r.res) != PausedText {
		t.Fatalf("call %+v", r)
	}
	g1 := h.input.nextGate(t) // the pause's release is in flight
	h.c.Cancel()
	h.untilState(core.StateIdle)
	h.input.noGate(t) // the cancel's release waits for it
	h.tools.setBlock("click", nil, false)

	h.c.Submit("two")
	h.nextTurn(a)
	h.untilState(core.StateThinking)
	out2 := h.call(a, "r2", "click")
	h.pendingCall(out2)
	close(g1)
	g2 := h.input.nextGate(t)
	h.pendingCall(out2)
	h.wantEffects()
	close(g2)
	if r := h.result(out2); r.res.IsError {
		t.Fatalf("call after releases %+v", r)
	}
	h.wantEffects("click")
	if n := h.input.count(); n != 2 {
		t.Fatalf("%d releases", n)
	}
}

// An effect stopped on its own (targeted cancel) or failed may leave input held: the next
// effect waits for a release, and a release already covering the call is not repeated.
func TestInterruptedOrFailedEffectReleasesFirst(t *testing.T) {
	t.Run("targeted cancel", func(t *testing.T) {
		h := newHarness(t, withDeps(func(d *Dependencies) { d.Timing.CleanupTimeout = waitFor }))
		h.holdReleases()
		block := make(chan struct{})
		defer close(block)
		h.tools.setBlock("click", block, false)
		a, _ := h.startTurn("q")
		out1 := h.call(a, "r1", "click")
		<-h.tools.runs
		h.tools.setBlock("click", nil, false)
		out2 := h.call(a, "r2", "click")
		if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r1"}); err != nil {
			t.Fatal(err)
		}
		if r := h.result(out1); text(r.res) != errToolCancelled.text {
			t.Fatalf("cancelled call %+v", r)
		}
		g := h.input.nextGate(t)
		h.pendingCall(out2)
		h.wantEffects()
		close(g)
		if r := h.result(out2); r.res.IsError {
			t.Fatalf("next call %+v", r)
		}
		h.wantEffects("click")
		if n := h.input.count(); n != 1 {
			t.Fatalf("%d releases", n)
		}
	})
	t.Run("failed effect", func(t *testing.T) {
		h := newHarness(t, withDeps(func(d *Dependencies) { d.Timing.CleanupTimeout = waitFor }))
		h.holdReleases()
		h.tools.setErr("click", errBoom)
		a, _ := h.startTurn("q")
		if r := h.result(h.call(a, "r1", "click")); !r.res.IsError || !strings.Contains(text(r.res), "boom") {
			t.Fatalf("failed call %+v", r)
		}
		g := h.input.nextGate(t)
		h.tools.setErr("click", nil)
		out2 := h.call(a, "r2", "click")
		h.pendingCall(out2)
		close(g)
		if r := h.result(out2); r.res.IsError {
			t.Fatalf("next call %+v", r)
		}
		if n := h.input.count(); n != 1 {
			t.Fatalf("%d releases", n)
		}
	})
	t.Run("pause covers it", func(t *testing.T) {
		h := newHarness(t)
		block := make(chan struct{})
		defer close(block)
		h.tools.setBlock("click", block, false)
		a, _ := h.startTurn("q")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		h.result(out)
		eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
		h.untilKind(core.EvStepFinished)
		time.Sleep(30 * time.Millisecond)
		if n := h.input.count(); n != 1 {
			t.Fatalf("%d releases for one stopped effect", n)
		}
	})
}

func TestPauseFromTrayPausesLikeATakeover(t *testing.T) {
	h := newHarness(t)
	h.c.Pause() // idle: nothing to pause
	if st := h.c.Status(); st.State == core.StatePaused {
		t.Fatal("Pause while idle must do nothing")
	}
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("click", block, false)
	a, _ := h.startTurn("do it")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.untilKind(core.EvStepStarted)

	h.c.Pause()
	if r := h.result(out); r.err != nil || !r.res.IsError {
		t.Fatalf("in-flight call must fail on pause: %+v", r)
	}
	if st := h.c.Status(); st.State != core.StatePaused {
		t.Fatalf("state %s", st.State)
	}
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
}

func TestUpdateSettingsAnnouncesTheChange(t *testing.T) {
	h := newHarness(t)
	s := h.c.Settings()
	s.Approvals = core.ApproveEverything
	if err := h.c.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}
	h.untilKind(core.EvSettings)
}
