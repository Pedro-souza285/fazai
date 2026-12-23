package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// startTurn submits text and returns the process and its Turn once Claude is thinking.
func (h *harness) startTurn(text string) (*fakeAgent, *fakeTurn) {
	h.t.Helper()
	h.c.Submit(text)
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.untilState(core.StateThinking)
	return a, ft
}

func TestInitGatesToolCalls(t *testing.T) {
	h := newHarness(t)
	h.agentHook = func(a *fakeAgent) { a.noInit = true }
	a, ft := h.startTurn("q")
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("call before init: %+v", r)
	}
	for _, bad := range [][]string{nil, {"mcp__fazai__"}, {"mcp__fazai__click", "Bash"}, {"mcp__other__x"}} {
		if err := a.opts.OnInit(agent.Init{Tools: bad}); err == nil {
			t.Fatalf("init with tools %q accepted", bad)
		}
	}
	if r := h.result(h.call(a, "r2", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("call after a rejected init: %+v", r)
	}
	if err := a.opts.OnInit(agent.Init{Tools: []string{"mcp__fazai__click"}}); err != nil {
		t.Fatal(err)
	}
	if r := h.result(h.call(a, "r3", "screenshot")); r.err != nil || r.res.IsError {
		t.Fatalf("call after init: %+v", r)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	h.c.NewConversation()
	if err := a.opts.OnInit(agent.Init{Tools: []string{"mcp__fazai__click"}}); err == nil {
		t.Fatal("init of a revoked session accepted")
	}
}

func TestCallAdmission(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("q")
	ctx := context.Background()
	cases := []struct {
		capability, id string
		want           error
	}{
		{"", "r1", ErrUnauthorized},
		{"wrong", "r1", ErrUnauthorized},
		{a.opts.SessionCapability + "x", "r1", ErrUnauthorized},
		{a.opts.SessionCapability, "", ErrBadRequest},
		{a.opts.SessionCapability, "has space", ErrBadRequest},
		{a.opts.SessionCapability, strings.Repeat("a", 129), ErrBadRequest},
	}
	for _, tc := range cases {
		if r := h.result(h.callCtx(ctx, tc.capability, tc.id, "click")); r.err != tc.want {
			t.Fatalf("cap %q id %q: %+v, want %v", tc.capability, tc.id, r, tc.want)
		}
	}
	// A caller that already gave up is never admitted, and its ID is spent.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if r := h.result(h.callCtx(gone, a.opts.SessionCapability, "g1", "click")); !r.res.IsError {
		t.Fatalf("pre-cancelled call: %+v", r)
	}
	if r := h.result(h.call(a, "g1", "click")); r.err != ErrStaleRequest {
		t.Fatalf("replayed pre-cancelled id: %+v", r)
	}
	if r := h.result(h.call(a, "u1", "nope")); r.err != nil || !r.res.IsError || !strings.Contains(text(r.res), "unknown tool") {
		t.Fatalf("unknown tool: %+v", r)
	}
	h.wantEffects()
	h.finish(ft, agent.Result{}, nil)
	evs := h.untilState(core.StateDone)
	if strings.Contains(seq(evs), "step") {
		t.Fatalf("refused calls produced steps: %s", seq(evs))
	}
	// After the turn: valid capability, but no active turn.
	if r := h.result(h.call(a, "after", "click")); r.err != nil || text(r.res) != noTaskText {
		t.Fatalf("call outside a turn: %+v", r)
	}
	h.wantEffects()
}

func TestRequestIDTombstones(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("one")
	if r := h.result(h.call(a, "r1", "screenshot")); r.res.IsError {
		t.Fatal(r)
	}
	// Linearized: once the result is delivered the ID is already finished, so a cancel racing
	// the reply is stale, never a live cancel.
	if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r1"}); err != ErrStaleRequest {
		t.Fatalf("cancel right after the result: %v", err)
	}
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != ErrStaleRequest {
		t.Fatalf("replay: %+v", r)
	}
	cp := mcp.CancelParams{Session: a.opts.SessionCapability}
	cp.RequestID = "r1"
	if err := h.c.CancelTool(cp); err != ErrStaleRequest {
		t.Fatalf("cancel of a finished call: %v", err)
	}
	// Cancel arrives before its call (frozen IPC may reorder): tombstoned, reported stale.
	cp.RequestID = "early"
	if err := h.c.CancelTool(cp); err != ErrStaleRequest {
		t.Fatalf("early cancel: %v", err)
	}
	if r := h.result(h.call(a, "early", "click")); r.err != ErrStaleRequest {
		t.Fatalf("late admission after cancel: %+v", r)
	}
	if err := h.c.CancelTool(mcp.CancelParams{Session: "wrong", RequestID: "x"}); err != ErrUnauthorized {
		t.Fatalf("cancel with a wrong capability: %v", err)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	// Next warm turn: the same capability still refuses every recorded ID.
	h.c.Submit("two")
	h.nextTurn(a)
	h.untilState(core.StateThinking)
	for _, id := range []string{"r1", "early"} {
		if r := h.result(h.call(a, id, "click")); r.err != ErrStaleRequest {
			t.Fatalf("%s in the next turn: %+v", id, r)
		}
	}
	h.wantEffects("screenshot") // only r1's own run in turn one; no replayed or tombstoned click
	h.c.NewConversation()
	h.untilState(core.StateIdle)
	h.c.Submit("three")
	b := h.nextAgent()
	h.nextTurn(b)
	if r := h.result(h.call(b, "r1", "screenshot")); r.err != nil || r.res.IsError {
		t.Fatalf("fresh capability refused a reused id: %+v", r)
	}
}

func TestApprovalAllow(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvApprovalRequested })
	if seq(evs) != "state:waiting approval_requested" {
		t.Fatalf("events %s", seq(evs))
	}
	ap := evs[1].Approval
	if ap.Detail != "exact send detail" || ap.StepID == "" || ap.Outcome != core.ApprovalPending || ap.Risk == "" ||
		ap.Expires.Sub(time.Now()) < 110*time.Second {
		t.Fatalf("approval %+v", ap)
	}
	h.pendingCall(out)
	h.wantEffects()
	h.c.Answer("ap-wrong", true)
	h.c.Answer("", true)
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("stale answer had an effect: %v", kinds(q))
	}
	h.c.Answer(ap.ID, true)
	h.c.Answer(ap.ID, false) // repeated: ignored
	if r := h.result(out); r.res.IsError {
		t.Fatalf("allowed call %+v", r)
	}
	evs = h.until(func(e core.Event) bool { return e.Kind == core.EvState && e.State == core.StateThinking })
	if seq(evs) != "approval_resolved state:acting step_started step_finished:ok state:thinking" ||
		evs[0].Approval.Outcome != core.ApprovalAllowed || evs[2].Step.ID != ap.StepID {
		t.Fatalf("events %s", seq(evs))
	}
	h.wantEffects("send")
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

// A refused step never ran, but it still has both times: history shows when it happened.
func TestRefusedStepHasItsTimes(t *testing.T) {
	h := newHarness(t)
	a, _ := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	h.c.Answer(h.untilKind(core.EvApprovalRequested).Approval.ID, false)
	st := h.untilKind(core.EvStepFinished).Step
	if st.Status != core.StepDenied || st.Start.IsZero() || !st.Start.Equal(st.End) {
		t.Fatalf("step %+v", st)
	}
	h.result(out)
}

func TestApprovalDeny(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	ap := h.untilKind(core.EvApprovalRequested).Approval
	h.c.Answer(ap.ID, false)
	if r := h.result(out); text(r.res) != deniedText || !r.res.IsError {
		t.Fatalf("denied call %+v", r)
	}
	evs := h.untilState(core.StateThinking)
	if seq(evs) != "approval_resolved step_finished:denied state:thinking" || evs[0].Approval.Outcome != core.ApprovalDenied {
		t.Fatalf("events %s", seq(evs))
	}
	h.c.Answer(ap.ID, true) // too late: resolved
	h.wantEffects()
	if h.c.Status().Pending != nil {
		t.Fatal("pending after deny")
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestApprovalTimeout(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Dependencies) { d.Timing.ApprovalTimeout = 40 * time.Millisecond }))
	a, _ := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	h.untilKind(core.EvApprovalRequested)
	if r := h.result(out); text(r.res) != expiredText {
		t.Fatalf("expired call %+v", r)
	}
	evs := h.untilState(core.StateThinking)
	if seq(evs) != "approval_resolved step_finished:denied state:thinking" || evs[0].Approval.Outcome != core.ApprovalExpired {
		t.Fatalf("events %s %+v", seq(evs), evs[0].Approval)
	}
	h.wantEffects()
}

// An answer after the deadline is an expiry, even if the timer hasn't been serviced yet.
func TestAnswerAfterDeadlineExpires(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := newHarness(t, withDeps(func(d *Dependencies) { d.Now = clk.now }))
	a, _ := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	ap := h.untilKind(core.EvApprovalRequested).Approval
	clk.add(121 * time.Second) // the real timer is still two minutes away
	h.c.Answer(ap.ID, true)
	if r := h.result(out); text(r.res) != expiredText {
		t.Fatalf("late answer %+v", r)
	}
	res := h.untilKind(core.EvApprovalResolved)
	if res.Approval.Outcome != core.ApprovalExpired {
		t.Fatalf("resolved %+v", res.Approval)
	}
	h.wantEffects()
}

func TestApprovalModes(t *testing.T) {
	cases := []struct {
		mode core.ApprovalMode
		tool string
		asks bool
	}{
		{core.ApproveNothing, "click", false},
		{core.ApproveNothing, "send", false},
		{core.ApproveNothing, "command", true},
		{core.ApproveConsequential, "click", false},
		{core.ApproveConsequential, "send", true},
		{core.ApproveConsequential, "command", true},
		{core.ApproveEverything, "screenshot", false},
		{core.ApproveEverything, "click", true},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode)+"/"+tc.tool, func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = tc.mode }))
			a, _ := h.startTurn("q")
			out := h.call(a, "r1", tc.tool)
			e := h.until(func(e core.Event) bool {
				return e.Kind == core.EvApprovalRequested || e.Kind == core.EvStepStarted
			})
			last := e[len(e)-1]
			if got := last.Kind == core.EvApprovalRequested; got != tc.asks {
				t.Fatalf("asked %v, want %v", got, tc.asks)
			}
			if tc.asks {
				if tc.tool == "command" && last.Approval.Title != "Run this command?" {
					t.Fatalf("title %q", last.Approval.Title)
				}
				h.c.Answer(last.Approval.ID, true)
			}
			if r := h.result(out); r.res.IsError {
				t.Fatalf("call %+v", r)
			}
			h.wantEffects(tc.tool)
		})
	}
}

func TestTargetedCancelDeniesItsApproval(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	h.untilKind(core.EvApprovalRequested)
	if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r1"}); err != nil {
		t.Fatal(err)
	}
	evs := h.untilState(core.StateThinking)
	if seq(evs) != "approval_resolved step_finished:denied state:thinking" || evs[0].Approval.Outcome != core.ApprovalDenied {
		t.Fatalf("events %s", seq(evs))
	}
	if r := h.result(out); text(r.res) != errToolCancelled.text {
		t.Fatalf("cancelled call %+v", r)
	}
	if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r1"}); err != ErrStaleRequest {
		t.Fatalf("second cancel: %v", err)
	}
	if r := h.result(h.call(a, "r1", "send")); r.err != ErrStaleRequest {
		t.Fatalf("replay after cancel: %+v", r)
	}
	h.wantEffects()
	// The turn goes on: another call still works.
	h.c.UpdateSettings(func() core.Settings { s := h.c.Settings(); s.Approvals = core.ApproveNothing; return s }())
	if r := h.result(h.call(a, "r2", "send")); r.res.IsError {
		t.Fatalf("next call %+v", r)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestCallsAreSerializedAndCancelTargetsOne(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	h.tools.setBlock("click", block, false)
	a, ft := h.startTurn("q")
	out1 := h.call(a, "r1", "click")
	<-h.tools.runs
	out2 := h.call(a, "r2", "click")
	out3 := h.call(a, "r3", "click")
	select {
	case <-h.tools.preps:
	case <-time.After(waitFor):
		t.Fatal("first call never prepared")
	}
	select {
	case name := <-h.tools.preps:
		t.Fatalf("%s prepared while another call holds the gate", name)
	case <-time.After(30 * time.Millisecond):
	}
	if err := h.c.CancelTool(mcp.CancelParams{Session: a.opts.SessionCapability, RequestID: "r2"}); err != nil {
		t.Fatal(err)
	}
	if r := h.result(out2); text(r.res) != errToolCancelled.text {
		t.Fatalf("queued cancelled call %+v", r)
	}
	h.pendingCall(out1)
	close(block)
	for _, o := range []<-chan callOut{out1, out3} {
		if r := h.result(o); r.res.IsError {
			t.Fatalf("call %+v", r)
		}
	}
	h.finish(ft, agent.Result{}, nil)
	evs := h.untilState(core.StateDone)
	if n := strings.Count(seq(evs), "step_started"); n != 2 {
		t.Fatalf("%d steps started: %s", n, seq(evs))
	}
	ids := map[string]bool{}
	for _, e := range evs {
		if e.Kind == core.EvStepStarted {
			ids[e.Step.ID] = true
		}
	}
	if len(ids) != 2 {
		t.Fatalf("step ids %v", ids)
	}
	h.wantEffects("click", "click")
}

func TestCallerGoneStopsCall(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("click", block, false)
	a, _ := h.startTurn("q")
	ctx, cancel := context.WithCancel(context.Background())
	out := h.callCtx(ctx, a.opts.SessionCapability, "r1", "click")
	<-h.tools.runs
	cancel()
	if r := h.result(out); text(r.res) != errToolCancelled.text {
		t.Fatalf("call %+v", r)
	}
	fin := h.untilKind(core.EvStepFinished)
	if fin.Step.Status != core.StepFailed || fin.Step.Error != "Cancelled" {
		t.Fatalf("step %+v", fin.Step)
	}
	h.wantEffects()
}

func TestAgentFinishesWhileApprovalPending(t *testing.T) {
	h := newHarness(t)
	a, ft := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	h.untilKind(core.EvApprovalRequested)
	h.finish(ft, agent.Result{}, nil)
	evs := h.untilState(core.StateDone)
	if seq(evs) != "approval_resolved step_finished:denied turn_done state:done" || evs[0].Approval.Outcome != core.ApprovalDenied {
		t.Fatalf("events %s", seq(evs))
	}
	if r := h.result(out); text(r.res) != cancelledText {
		t.Fatalf("call %+v", r)
	}
	if h.c.Status().Pending != nil {
		t.Fatal("approval still pending")
	}
	h.wantEffects()
}
