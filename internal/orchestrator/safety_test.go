package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// noRun fails if any tool effect started (Prepare may run; Run must not).
func (h *harness) noRun() {
	h.t.Helper()
	select {
	case name := <-h.tools.runs:
		h.t.Fatalf("%s ran", name)
	case <-time.After(30 * time.Millisecond):
	}
}

func (h *harness) nextRun() string {
	h.t.Helper()
	select {
	case name := <-h.tools.runs:
		return name
	case <-time.After(waitFor):
		h.t.Fatal("no tool ran")
	}
	return ""
}

// An approval that is over (denied, expired, cancelled, or from an ended turn) must never answer
// the next approval request, whatever its ID.
func TestStaleApprovalCannotAnswerNextStep(t *testing.T) {
	cases := []struct {
		name string
		end  func(h *harness, a *fakeAgent, clk *clock, ap *core.Approval)
	}{
		{"denied", func(h *harness, _ *fakeAgent, _ *clock, ap *core.Approval) { h.c.Answer(ap.ID, false) }},
		{"expired", func(h *harness, _ *fakeAgent, clk *clock, ap *core.Approval) {
			clk.add(121 * time.Second)
			h.c.Answer(ap.ID, true) // too late: expires it
		}},
		{"call cancelled", func(h *harness, a *fakeAgent, _ *clock, _ *core.Approval) {
			if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r1"}); err != nil {
				h.t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clk := &clock{t: time.Unix(1000, 0)}
			h := newHarness(t, withDeps(func(d *Dependencies) { d.Now = clk.now }))
			a, _ := h.startTurn("send it")
			out1 := h.call(a, "r1", "send")
			ap1 := h.untilKind(core.EvApprovalRequested).Approval
			tc.end(h, a, clk, ap1)
			if r := h.result(out1); !r.res.IsError {
				t.Fatalf("first call %+v", r)
			}
			h.untilKind(core.EvApprovalResolved)

			out2 := h.call(a, "r2", "send")
			ap2 := h.untilKind(core.EvApprovalRequested).Approval
			if ap2.ID == ap1.ID {
				t.Fatal("approval id reused")
			}
			h.c.Answer(ap1.ID, true)
			if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
				t.Fatalf("stale answer had an effect: %v", kinds(q))
			}
			h.pendingCall(out2)
			if p := h.c.Status().Pending; p == nil || p.ID != ap2.ID {
				t.Fatalf("pending %+v", p)
			}
			h.noRun()
			h.c.Answer(ap2.ID, false)
			if r := h.result(out2); text(r.res) != deniedText {
				t.Fatalf("second call %+v", r)
			}
			h.wantEffects()
		})
	}
	t.Run("previous turn", func(t *testing.T) {
		h := newHarness(t)
		a, _ := h.startTurn("send it")
		out1 := h.call(a, "r1", "send")
		ap1 := h.untilKind(core.EvApprovalRequested).Approval
		h.c.Cancel()
		h.untilState(core.StateIdle)
		h.result(out1)
		h.c.Submit("send it again")
		h.nextTurn(a)
		h.untilState(core.StateThinking)
		out2 := h.call(a, "r2", "send")
		ap2 := h.untilKind(core.EvApprovalRequested).Approval
		h.c.Answer(ap1.ID, true)
		h.pendingCall(out2)
		h.noRun()
		if p := h.c.Status().Pending; p == nil || p.ID != ap2.ID {
			t.Fatalf("pending %+v", p)
		}
		h.c.Answer(ap2.ID, true)
		if r := h.result(out2); r.res.IsError {
			t.Fatalf("second call %+v", r)
		}
		h.wantEffects("send")
	})
}

// run_command asks in every approval mode, with its own title, and a denial never runs it;
// nothing runs while the approval is pending.
func TestMandatoryApprovalInEveryMode(t *testing.T) {
	for _, mode := range []core.ApprovalMode{core.ApproveNothing, core.ApproveConsequential, core.ApproveEverything} {
		t.Run(string(mode), func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = mode }))
			a, _ := h.startTurn("run it")
			out := h.call(a, "r1", "command")
			ap := h.untilKind(core.EvApprovalRequested).Approval
			if ap.Title != "Run this command?" || ap.Detail != "exact command detail" {
				t.Fatalf("approval %+v", ap)
			}
			h.noRun()
			h.c.Answer(ap.ID, false)
			if r := h.result(out); text(r.res) != deniedText {
				t.Fatalf("call %+v", r)
			}
			h.noRun()
			h.wantEffects()
		})
	}
}

// A consequential action that changes nothing on the desktop by itself (opening a URL that
// submits a form, say) still asks in consequential and everything modes.
func TestConsequentialWithoutMutation(t *testing.T) {
	cases := []struct {
		mode  core.ApprovalMode
		asks  bool
		title string
	}{
		{core.ApproveNothing, false, ""},
		{core.ApproveConsequential, true, "Allow this action?"},
		{core.ApproveEverything, true, "Allow this action?"},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode), func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = tc.mode }))
			h.tools.mu.Lock()
			h.tools.specs["open"] = &toolSpec{consequential: true}
			h.tools.mu.Unlock()
			a, _ := h.startTurn("open it")
			out := h.call(a, "r1", "open")
			evs := h.until(func(e core.Event) bool {
				return e.Kind == core.EvApprovalRequested || e.Kind == core.EvStepStarted
			})
			last := evs[len(evs)-1]
			if got := last.Kind == core.EvApprovalRequested; got != tc.asks {
				t.Fatalf("asked %v, want %v", got, tc.asks)
			}
			if tc.asks {
				if last.Approval.Title != tc.title {
					t.Fatalf("title %q", last.Approval.Title)
				}
				h.noRun()
				h.c.Answer(last.Approval.ID, true)
			}
			if r := h.result(out); r.res.IsError {
				t.Fatalf("call %+v", r)
			}
			h.wantEffects("open")
		})
	}
}

// A tool that reports failure as an error result (not a Go error) may still have pressed
// something: its step fails with the result's text, and the next effect waits for a release.
func TestErrorResultReleasesFirst(t *testing.T) {
	cases := []struct {
		name    string
		content []mcp.Content
		step    string
	}{
		{"with text", []mcp.Content{{Type: "image", Data: "x"}, {Type: "text", Text: "Couldn't find the button"}}, "Couldn't find the button"},
		{"no text", nil, "Failed"},
		{"blank text", []mcp.Content{{Type: "text", Text: " \n"}}, "Failed"},
		{"first line only", []mcp.Content{{Type: "text", Text: "Exit code 2.\n--- stdout ---\nTOKEN=hunter2\n"}}, "Exit code 2."},
		{"long line", []mcp.Content{{Type: "text", Text: strings.Repeat("é", 400)}}, strings.Repeat("é", 300) + "…"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withDeps(func(d *Dependencies) { d.Timing.CleanupTimeout = waitFor }))
			h.holdReleases()
			h.tools.setResult("click", &mcp.CallResult{Content: tc.content, IsError: true})
			a, _ := h.startTurn("q")
			r := h.result(h.call(a, "r1", "click"))
			if r.err != nil || !r.res.IsError || len(r.res.Content) != len(tc.content) {
				t.Fatalf("failed call %+v", r)
			}
			fin := h.untilKind(core.EvStepFinished)
			if fin.Step.Status != core.StepFailed || fin.Step.Error != tc.step {
				t.Fatalf("step %+v", fin.Step)
			}
			g := h.input.nextGate(t)
			h.tools.setResult("click", nil)
			<-h.tools.runs
			out2 := h.call(a, "r2", "click")
			h.pendingCall(out2)
			h.noRun()
			close(g)
			if r := h.result(out2); r.res.IsError {
				t.Fatalf("next call %+v", r)
			}
			if n := h.input.count(); n != 1 {
				t.Fatalf("%d releases", n)
			}
		})
	}
}

// Annotation clears run off the lock; a step of a later turn must not start before they reached
// the UI, or the late clear would erase what the step draws.
func TestOverlayClearsBeforeNextStep(t *testing.T) {
	t.Run("turn end", func(t *testing.T) {
		h := newHarness(t)
		a, ft := h.startTurn("one")
		release := h.holdClears()
		h.finish(ft, agent.Result{}, nil)
		h.untilState(core.StateDone)
		h.nextClear()
		h.c.Submit("two")
		h.nextTurn(a)
		h.untilState(core.StateThinking)
		out := h.call(a, "r1", "screenshot")
		h.pendingCall(out)
		h.noRun()
		release()
		h.nextRun()
		if n := h.overlay.clears.Load(); n != 1 {
			t.Fatalf("step ran after %d clears", n)
		}
		if r := h.result(out); r.res.IsError {
			t.Fatalf("call %+v", r)
		}
	})
	t.Run("pause then cancel", func(t *testing.T) {
		h := newHarness(t)
		a, _ := h.startTurn("one")
		release := h.holdClears()
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		h.untilState(core.StatePaused)
		h.nextClear()
		h.c.Cancel() // a second clear, which can't finish before the held one
		h.untilState(core.StateIdle)
		h.c.Submit("two")
		h.nextTurn(a)
		h.untilState(core.StateThinking)
		out := h.call(a, "r1", "click")
		h.pendingCall(out)
		h.noRun()
		release()
		h.nextRun()
		if n := h.overlay.clears.Load(); n != 2 {
			t.Fatalf("step ran after %d of 2 clears", n)
		}
		if r := h.result(out); r.res.IsError {
			t.Fatalf("call %+v", r)
		}
	})
	t.Run("resume", func(t *testing.T) {
		h := newHarness(t)
		a, _ := h.startTurn("one")
		release := h.holdClears()
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		h.untilState(core.StatePaused)
		h.nextClear()
		h.c.Resume()
		h.nextTurn(a)
		out := h.call(a, "r1", "click")
		h.pendingCall(out)
		h.noRun()
		release()
		h.nextRun()
		if r := h.result(out); r.res.IsError {
			t.Fatalf("call %+v", r)
		}
	})
	t.Run("cancel while waiting", func(t *testing.T) {
		h := newHarness(t)
		a, ft := h.startTurn("one")
		h.holdClears()
		h.finish(ft, agent.Result{}, nil)
		h.untilState(core.StateDone)
		h.c.Submit("two")
		h.nextTurn(a)
		h.untilState(core.StateThinking)
		out := h.call(a, "r1", "click")
		h.pendingCall(out)
		if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r1"}); err != nil {
			t.Fatal(err)
		}
		if r := h.result(out); text(r.res) != errToolCancelled.text {
			t.Fatalf("call %+v", r)
		}
		h.noRun()
		if strings.Contains(seq(h.quiet(30*time.Millisecond)), "step") {
			t.Fatal("a step started")
		}
	})
}

// Pausing again before a resume took effect supersedes it: the first Resume never sends its
// follow-up, and only the next Resume does, once the noncooperative effect ended.
func TestPauseAgainBeforeResumeTakesEffect(t *testing.T) {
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
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Key})
	h.untilState(core.StatePaused)
	close(block)
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
	h.noTurn(a, 30*time.Millisecond)
	if ft.ctx.Err() != nil {
		t.Fatal("the superseded resume interrupted Claude")
	}
	if st := h.c.Status().State; st != core.StatePaused {
		t.Fatalf("state %s", st)
	}
	h.c.Resume()
	ft2 := h.nextTurn(a)
	if !strings.HasPrefix(ft2.text, followUpPrefix) {
		t.Fatalf("follow-up %q", ft2.text)
	}
	h.turnReturned(ft)
	h.noTurn(a, 30*time.Millisecond)
	if n := h.input.count(); n != 1 {
		t.Fatalf("%d releases", n)
	}
}

// Cancel while a resume waits for a noncooperative effect: no follow-up ever, the release still
// waits for the effect, and nothing is published after the turn ended.
func TestCancelWhileResumeWaits(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	h.tools.setBlock("click", block, true)
	a, ft := h.startTurn("do it")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Click})
	h.result(out)
	h.c.Resume()
	h.untilState(core.StateThinking)
	h.c.Cancel()
	evs := h.untilState(core.StateIdle)
	if !strings.HasSuffix(seq(evs), "turn_done state:idle") {
		t.Fatalf("events %s", seq(evs))
	}
	h.turnReturned(ft)
	if n := h.input.count(); n != 0 {
		t.Fatal("released before the effect ended")
	}
	close(block)
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
	h.noTurn(a, 30*time.Millisecond)
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("events after cancel %v", kinds(q))
	}
}

// A new conversation while a paused effect ignores cancellation: the queued call behind it never
// prepares, the new process's first action waits for the old effect and its release, and the old
// call publishes nothing into the new conversation.
func TestNewConversationWhileEffectOutlivesPause(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	h.tools.setBlock("click", block, true)
	a, _ := h.startTurn("one")
	out1 := h.call(a, "r1", "click")
	<-h.tools.runs
	<-h.tools.preps
	out2 := h.call(a, "r2", "click") // queued behind r1
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	for _, o := range []<-chan callOut{out1, out2} {
		if r := h.result(o); text(r.res) != PausedText {
			t.Fatalf("call %+v", r)
		}
	}
	select {
	case name := <-h.tools.preps:
		t.Fatalf("queued %s prepared after the pause", name)
	default:
	}
	h.c.NewConversation()
	h.untilKind(core.EvConversationReset)
	h.tools.setBlock("click", nil, false)

	h.c.Submit("two")
	b := h.nextAgent()
	h.nextTurn(b)
	h.untilState(core.StateThinking)
	out3 := h.call(b, "r1", "click")
	h.pendingCall(out3)
	h.noRun()
	h.wantEffects()
	if h.input.count() != 0 {
		t.Fatal("released under the running effect")
	}
	close(block)
	if r := h.result(out3); r.res.IsError {
		t.Fatalf("new call %+v", r)
	}
	if n := h.input.count(); n < 1 {
		t.Fatal("new effect ran before the release")
	}
	h.wantEffects("click", "click") // the old noncooperative one, then the new one
	evs := h.quiet(30 * time.Millisecond)
	if seq(evs) != "state:acting step_started step_finished:ok state:thinking" {
		t.Fatalf("events in the new conversation %s", seq(evs))
	}
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role == core.RoleStep && m.Step.Status != core.StepOK {
			t.Fatalf("old step leaked into the new conversation: %+v", m.Step)
		}
	}
}

// Heartbeat expiry while a click runs stops it like any watcher failure; once reports come back
// the same turn may act again.
func TestHeartbeatExpiryWhileActingAndRecovery(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := newHarness(t, withDeps(func(d *Dependencies) {
		d.Now = clk.now
		d.Timing.TakeoverStale = time.Second
	}))
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("click", block, false)
	a, _ := h.startTurn("q")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.untilKind(core.EvStepStarted)
	clk.add(2 * time.Second)
	h.c.Recheck() // what Run's tick does
	if r := h.result(out); text(r.res) != errUnhealthy.text {
		t.Fatalf("running call %+v", r)
	}
	fin := h.untilKind(core.EvStepFinished)
	if fin.Step.Error != "Stopped: takeover detection failed" {
		t.Fatalf("step %+v", fin.Step)
	}
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
	h.tools.setBlock("click", nil, false)
	if r := h.result(h.call(a, "r2", "click")); text(r.res) != watcherDownText {
		t.Fatalf("click while stale %+v", r)
	}
	h.c.ReportTakeover(healthy)
	h.until(func(e core.Event) bool { return e.Kind == core.EvHealth && e.Health.Takeover == "" })
	if r := h.result(h.call(a, "r3", "click")); r.res.IsError {
		t.Fatalf("click after recovery %+v", r)
	}
	h.wantEffects("click")
}

// Turning the takeover requirement off mid-turn lets acting go on without the watcher, with
// the notice saying so.
func TestTakeoverOptOutMidTurn(t *testing.T) {
	h := newHarness(t, noWatcher)
	a, _ := h.startTurn("q")
	if r := h.result(h.call(a, "r1", "click")); text(r.res) != watcherDownText {
		t.Fatalf("click without watcher %+v", r)
	}
	set := h.c.Settings()
	set.NeedTakeover = false
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	out := h.call(a, "r2", "click")
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvStepStarted })
	if !strings.Contains(seq(evs), "notice") {
		t.Fatalf("no notice before acting: %s", seq(evs))
	}
	if r := h.result(out); r.res.IsError {
		t.Fatalf("click %+v", r)
	}
	h.wantEffects("click")
}

// Nothing of an ended turn is published late: a noncooperative effect that returns after
// Claude finished reports neither a step nor a second terminal event.
func TestNoLateEventsAfterTurnEnds(t *testing.T) {
	t.Run("effect outlives the turn", func(t *testing.T) {
		h := newHarness(t)
		block := make(chan struct{})
		h.tools.setBlock("click", block, true)
		a, ft := h.startTurn("q")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		h.finish(ft, agent.Result{}, nil)
		evs := h.untilState(core.StateDone)
		if strings.Count(seq(evs), "turn_done") != 1 {
			t.Fatalf("events %s", seq(evs))
		}
		if r := h.result(out); text(r.res) != cancelledText {
			t.Fatalf("call %+v", r)
		}
		close(block)
		eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
		if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
			t.Fatalf("events after the turn %v", kinds(q))
		}
	})
}

// Allow and Cancel back to back: whichever way the worker interleaves, nothing is performed,
// the call reports the cancel, and the turn ends exactly once.
func TestAllowThenCancel(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("send", block, false)
	a, _ := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	ap := h.untilKind(core.EvApprovalRequested).Approval
	h.c.Answer(ap.ID, true)
	h.c.Cancel()
	evs := h.untilState(core.StateIdle)
	if strings.Count(seq(evs), "turn_done") != 1 {
		t.Fatalf("events %s", seq(evs))
	}
	if r := h.result(out); text(r.res) != cancelledText {
		t.Fatalf("call %+v", r)
	}
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("events after cancel %v", kinds(q))
	}
	h.wantEffects()
}

// A noncooperative effect that draws after the pause's clear: the pause clears at once, then
// again once that effect ended, and the next step starts only after the second clear.
func TestLateAnnotationClearedBeforeNextStep(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	var unblock sync.Once
	free := func() { unblock.Do(func() { close(block) }) }
	t.Cleanup(free) // before the harness's Close, even if the test fails first
	h.tools.setBlock("click", block, true)
	h.tools.setDraw("click", func() { h.overlay.Annotate(core.Annotation{Kind: core.AnnCircle}) })
	a, _ := h.startTurn("do it")
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	if r := h.result(out); text(r.res) != PausedText {
		t.Fatalf("call %+v", r)
	}
	h.nextClear()
	eventually(t, "the pause's first clear", func() bool { return h.overlay.clears.Load() == 1 })
	h.tools.setBlock("click", nil, false)
	h.tools.setDraw("click", nil)
	h.c.Resume()
	h.untilState(core.StateThinking)

	free() // the old effect draws now, after the first clear
	ft2 := h.nextTurn(a)
	if !strings.HasPrefix(ft2.text, followUpPrefix) {
		t.Fatalf("follow-up %q", ft2.text)
	}
	out2 := h.call(a, "r2", "screenshot")
	if name := h.nextRun(); name != "screenshot" {
		t.Fatalf("ran %q", name)
	}
	if n := h.overlay.live.Load(); n != 0 {
		t.Fatalf("%d stale annotations on screen when the next step started", n)
	}
	if n := h.overlay.clears.Load(); n != 2 {
		t.Fatalf("%d clears", n)
	}
	if r := h.result(out2); r.res.IsError {
		t.Fatalf("call %+v", r)
	}
}

// After an allowed approval the call may still wait (for an annotation clear); physical input
// during that wait must pause and stop it, since nothing is pending any more.
func TestTakeoverAfterApprovalBeforeActing(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("one")
	h.holdClears()
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	h.c.Submit("two")
	h.nextTurn(a)
	h.untilState(core.StateThinking)
	out := h.call(a, "r1", "send")
	ap := h.untilKind(core.EvApprovalRequested).Approval
	h.c.Answer(ap.ID, true)
	evs := h.untilState(core.StateThinking)
	if seq(evs) != "approval_resolved state:thinking" {
		t.Fatalf("events %s", seq(evs))
	}
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Click})
	h.untilState(core.StatePaused)
	if r := h.result(out); text(r.res) != PausedText {
		t.Fatalf("call %+v", r)
	}
	h.noRun()
	h.wantEffects()
	if q := h.quiet(30 * time.Millisecond); strings.Contains(seq(q), "step") {
		t.Fatalf("events %s", seq(q))
	}
}

// groupKillErr is what the command tool returns when its ctx ended but killing the process
// group failed: the cancel joined with the typed kill error, wrapped with the tool name.
func groupKillErr() error {
	ke := &tools.GroupKillError{Err: errors.New("signal process group 42: operation not permitted")}
	return fmt.Errorf("tools: run_command: %w", errors.Join(context.Canceled, ke))
}

// A command that may outlive its stop is reported to the user once, in plain words, while
// Claude still gets the exact stop text; an ended turn gets the notice but no late step or
// terminal event.
func TestCommandGroupKillFailure(t *testing.T) {
	wantNotice := func(t *testing.T, evs []core.Event) {
		t.Helper()
		n := 0
		for _, e := range evs {
			if e.Kind == core.EvNotice && e.Text == strayCmdNotice {
				n++
			}
			if e.Kind == core.EvNotice && (strings.Contains(e.Text, "42") || strings.Contains(e.Text, "permitted")) {
				t.Fatalf("diagnostics in notice %q", e.Text)
			}
		}
		if n != 1 {
			t.Fatalf("%d command notices in %s", n, seq(evs))
		}
	}
	t.Run("paused", func(t *testing.T) {
		h := newHarness(t)
		block := make(chan struct{})
		defer close(block)
		h.tools.setBlock("click", block, false)
		h.tools.setStopErr("click", groupKillErr())
		a, _ := h.startTurn("run it")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		h.untilKind(core.EvStepStarted)
		h.c.HandleTakeover(takeover.Event{Kind: takeover.Key})
		if r := h.result(out); text(r.res) != PausedText {
			t.Fatalf("call %+v", r)
		}
		evs := h.until(func(e core.Event) bool { return e.Kind == core.EvStepFinished })
		if fin := evs[len(evs)-1]; fin.Step.Error != "Stopped: you took over" {
			t.Fatalf("step %+v", fin.Step)
		}
		evs = append(evs, h.quiet(30*time.Millisecond)...)
		wantNotice(t, evs)
	})
	t.Run("turn cancelled", func(t *testing.T) {
		h := newHarness(t)
		block := make(chan struct{})
		defer close(block)
		h.tools.setBlock("click", block, false)
		h.tools.setStopErr("click", groupKillErr())
		a, _ := h.startTurn("run it")
		out := h.call(a, "r1", "click")
		<-h.tools.runs
		h.untilKind(core.EvStepStarted)
		h.c.Cancel()
		h.untilState(core.StateIdle)
		if r := h.result(out); text(r.res) != cancelledText {
			t.Fatalf("call %+v", r)
		}
		evs := h.quiet(50 * time.Millisecond)
		if seq(evs) != "notice" {
			t.Fatalf("events after the turn ended %s", seq(evs))
		}
		wantNotice(t, evs)
	})
	t.Run("not stopped", func(t *testing.T) {
		h := newHarness(t)
		h.tools.setErr("click", groupKillErr())
		a, _ := h.startTurn("run it")
		if r := h.result(h.call(a, "r1", "click")); !r.res.IsError || !strings.Contains(text(r.res), "process group") {
			t.Fatalf("call %+v", r)
		}
		evs := h.untilState(core.StateThinking)
		evs = append(evs, h.quiet(30*time.Millisecond)...)
		if strings.Contains(seq(evs), "notice") {
			t.Fatalf("extra notice for a failure its step shows: %s", seq(evs))
		}
	})
}
