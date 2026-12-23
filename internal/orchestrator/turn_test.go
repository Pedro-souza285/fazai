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

// runTurn submits text, plays one assistant message and finishes the turn.
func (h *harness) runTurn(a *fakeAgent, text, reply string) *fakeAgent {
	h.t.Helper()
	h.c.Submit(text)
	if a == nil {
		a = h.nextAgent()
	}
	ft := h.nextTurn(a)
	if ft.text != text {
		h.t.Fatalf("Claude got %q, want %q", ft.text, text)
	}
	h.emit(ft, agent.AssistantText{ID: "m-" + text, Text: reply})
	h.finish(ft, agent.Result{Model: "opus"}, nil)
	h.untilState(core.StateDone)
	return a
}

func TestTypedTurnEventGrammar(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("  open the repo  ")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if ft.text != "open the repo" {
		t.Fatalf("turn text %q", ft.text)
	}
	h.emit(ft, agent.Delta{Text: "Hel"})
	h.emit(ft, agent.ToolUse{ID: "tu1", Name: "mcp__fazai__screenshot"}) // metadata only: no step
	h.emit(ft, agent.Delta{Text: "lo"})
	r := h.result(h.call(a, "r1", "screenshot"))
	if r.err != nil || r.res.IsError || text(r.res) != "screenshot ok" {
		t.Fatalf("screenshot = %+v", r)
	}
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "Hello"})
	h.finish(ft, agent.Result{Model: "opus", CostUSD: 0.25}, nil)
	evs := h.untilState(core.StateDone)

	want := "user_message state:thinking assistant_delta assistant_delta state:acting step_started step_finished:ok state:thinking assistant_message turn_done state:done"
	if got := seq(evs); got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
	st := h.c.Status()
	var started, finished *core.Step
	for _, e := range evs {
		if e.Turn != 1 || e.Conversation != st.Conversation.ID {
			t.Fatalf("event %s stamped %s/%d, want %s/1", e.Kind, e.Conversation, e.Turn, st.Conversation.ID)
		}
		switch e.Kind {
		case core.EvUserMessage:
			if e.Text != "open the repo" {
				t.Fatalf("user message %q", e.Text)
			}
		case core.EvAssistantMessage:
			if e.Text != "Hello" {
				t.Fatalf("assistant message %q", e.Text)
			}
		case core.EvStepStarted:
			started = e.Step
		case core.EvStepFinished:
			finished = e.Step
		case core.EvTurnDone:
			if u := e.Usage; u.Steps != 1 || u.Model != "opus" || u.CostUSD != 0.25 || u.Cancelled {
				t.Fatalf("usage %+v", u)
			}
		}
	}
	if started.ID == "" || started.ID != finished.ID || started.Status != core.StepRunning || started.Target == nil {
		t.Fatalf("steps started %+v finished %+v", started, finished)
	}
	if st.State != core.StateDone || st.Pending != nil {
		t.Fatalf("status %s pending %v", st.State, st.Pending)
	}
	var roles []string
	for _, m := range st.Conversation.Messages {
		roles = append(roles, string(m.Role))
	}
	if strings.Join(roles, ",") != "user,step,assistant" || st.Conversation.Title != "open the repo" {
		t.Fatalf("history %v title %q", roles, st.Conversation.Title)
	}
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("events after done: %v", kinds(q))
	}
}

func TestAssistantTextReconcilesDeltas(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("q")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.emit(ft, agent.Delta{Text: "Helo"})
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "Hello", Replace: true})
	// Claude resends a growing message under the same ID: replaced, not duplicated.
	h.emit(ft, agent.AssistantText{ID: "m1", Text: "Hello there"})
	h.emit(ft, agent.Delta{Text: "tail without final"})
	h.finish(ft, agent.Result{}, nil)
	evs := h.untilState(core.StateDone)
	var msgs []string
	for _, e := range evs {
		if e.Kind == core.EvAssistantMessage {
			msgs = append(msgs, e.Text)
		}
	}
	if strings.Join(msgs, "|") != "Hello|Hello there|tail without final" {
		t.Fatalf("assistant messages %q", msgs)
	}
	var hist []string
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role == core.RoleAssistant {
			hist = append(hist, m.Text)
		}
	}
	if strings.Join(hist, "|") != "Hello there|tail without final" {
		t.Fatalf("history %q", hist)
	}
}

func TestStaleAgentCallbacksAreDropped(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("q")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.c.Cancel()
	h.untilState(core.StateIdle)
	h.turnReturned(ft)
	ft.fn(agent.Delta{Text: "late"})
	ft.fn(agent.AssistantText{ID: "x", Text: "late"})
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("stale events: %v", kinds(q))
	}
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role == core.RoleAssistant {
			t.Fatalf("stale text recorded: %q", m.Text)
		}
	}
}

func TestStatusAndEventsAreCopies(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = core.ApproveEverything }))
	h.c.Submit("q")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	out := h.call(a, "r1", "click")
	req := h.untilKind(core.EvApprovalRequested)
	st := h.c.Status()
	if st.Pending == nil || st.Pending.ID != req.Approval.ID || st.State != core.StateWaiting {
		t.Fatalf("status pending %+v state %s", st.Pending, st.State)
	}
	st.Pending.Outcome = core.ApprovalAllowed
	st.Pending.Detail = "tampered"
	req.Approval.Detail = "tampered"
	if p := h.c.Status().Pending; p.Detail != "exact click detail" || p.Outcome != core.ApprovalPending {
		t.Fatalf("pending mutated through a copy: %+v", p)
	}
	h.c.Answer(req.Approval.ID, true)
	started := h.untilKind(core.EvStepStarted)
	started.Step.Target.X = 999
	started.Step.Title = "tampered"
	if r := h.result(out); r.res.IsError {
		t.Fatalf("click %+v", r)
	}
	fin := h.untilKind(core.EvStepFinished)
	if fin.Step.Target.X != 10 || fin.Step.Title != "Doing click" {
		t.Fatalf("finished step shares memory with started: %+v", fin.Step)
	}
	st = h.c.Status()
	st.Conversation.Messages[1].Step.Target.Y = 999
	st.Conversation.Messages[0].Text = "tampered"
	again := h.c.Status()
	if again.Conversation.Messages[1].Step.Target.Y != 20 || again.Conversation.Messages[0].Text != "q" {
		t.Fatalf("history mutated through a copy: %+v", again.Conversation.Messages)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestSubmitIgnoresBlankAndBusy(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("   ")
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("blank submit produced %v", kinds(q))
	}
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.c.Submit("two")
	h.c.Listen()
	h.noTurn(a, 30*time.Millisecond)
	h.finish(ft, agent.Result{}, nil)
	evs := h.untilState(core.StateDone)
	if n := strings.Count(seq(evs), "user_message"); n != 1 {
		t.Fatalf("user messages %d in %s", n, seq(evs))
	}
	if evs[len(evs)-1].Turn != 1 {
		t.Fatalf("turn %d", evs[len(evs)-1].Turn)
	}
}

func TestWarmFollowUpKeepsProcess(t *testing.T) {
	h := newHarness(t)
	a := h.runTurn(nil, "one", "first")
	if len(a.opts.Continuity) != 0 || len(a.opts.SessionCapability) < 52 {
		t.Fatalf("first process continuity %v capability %q", a.opts.Continuity, a.opts.SessionCapability)
	}
	h.runTurn(a, "two", "second")
	h.noAgent()
	if h.c.Status().Conversation.Messages[2].Text != "two" {
		t.Fatal("follow-up not in the same conversation")
	}
}

func TestContinueWithinExpiryStartsNewConversation(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	h := newHarness(t, withDeps(func(d *Dependencies) { d.Now = clk.now }))
	a := h.runTurn(nil, "one", "first")
	oldConv := h.c.Status().Conversation.ID
	clk.add(3*time.Minute + time.Second)
	h.c.Submit("two")
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvUserMessage })
	if evs[0].Kind != core.EvConversationReset || evs[0].Conversation == oldConv || evs[0].Turn != 0 {
		t.Fatalf("first event %+v", evs[0])
	}
	if evs[len(evs)-1].Turn != 1 {
		t.Fatalf("turn after reset %d", evs[len(evs)-1].Turn)
	}
	b := h.nextAgent()
	if b.opts.SessionCapability == a.opts.SessionCapability || len(b.opts.Continuity) != 0 {
		t.Fatalf("new process reused capability or got old continuity")
	}
	eventually(t, "old process closed", func() bool { return a.closes.Load() > 0 })
	list, _ := h.c.Conversations()
	if len(list) != 2 || list[1].ID != oldConv || list[1].Turns != 1 {
		t.Fatalf("conversations %+v", list)
	}
	old, err := h.c.LoadConversation(oldConv)
	if err != nil || len(old.Messages) != 2 {
		t.Fatalf("archived %+v %v", old, err)
	}
}

func TestNewConversationRevokesAndResetsIdle(t *testing.T) {
	h := newHarness(t)
	a := h.runTurn(nil, "one", "first")
	h.c.NewConversation()
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvState })
	if seq(evs) != "conversation_reset state:idle" {
		t.Fatalf("events %s", seq(evs))
	}
	if r := h.result(h.call(a, "r1", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("old capability: %+v", r)
	}
	eventually(t, "old process closed", func() bool { return a.closes.Load() > 0 })
	if h.c.Status().State != core.StateIdle || len(h.c.Status().Conversation.Messages) != 0 {
		t.Fatal("not reset")
	}
}

func TestNewConversationCancelsBusyTurn(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.untilState(core.StateThinking)
	h.c.NewConversation()
	evs := h.until(func(e core.Event) bool { return e.Kind == core.EvConversationReset })
	if seq(evs) != "turn_done state:idle conversation_reset" || !evs[0].Usage.Cancelled {
		t.Fatalf("events %s", seq(evs))
	}
	h.turnReturned(ft)
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("extra events %v", kinds(q))
	}
}

func TestModelChangeRestartsProcessWithContinuity(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	if r := h.result(h.call(a, "r1", "screenshot")); r.res.IsError {
		t.Fatal(r)
	}
	h.emit(ft, agent.AssistantText{ID: "m", Text: "first"})
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)

	set := h.c.Settings()
	set.Model, set.Effort = "opus", "high"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.c.Submit("two")
	b := h.nextAgent()
	if b.opts.Model != "opus" || b.opts.Effort != "high" || b.opts.SessionCapability == a.opts.SessionCapability {
		t.Fatalf("new process opts %+v", b.opts)
	}
	var cont []string
	for _, e := range b.opts.Continuity {
		cont = append(cont, string(e.Role)+":"+e.Text)
	}
	want := "user:one|step:Doing screenshot (ok): exact screenshot detail|assistant:first"
	if strings.Join(cont, "|") != want {
		t.Fatalf("continuity\n got %s\nwant %s", strings.Join(cont, "|"), want)
	}
	if ft := h.nextTurn(b); ft.text != "two" {
		t.Fatalf("turn %q", ft.text)
	}
	eventually(t, "old process closed", func() bool { return a.closes.Load() > 0 })
	if r := h.result(h.call(a, "r2", "screenshot")); r.err != ErrUnauthorized {
		t.Fatalf("old capability accepted: %+v", r)
	}
}

func TestInvalidSettingsRejected(t *testing.T) {
	h := newHarness(t)
	set := h.c.Settings()
	set.Approvals = "sometimes"
	if err := h.c.UpdateSettings(set); err == nil {
		t.Fatal("invalid settings accepted")
	}
	if h.c.Settings().Approvals != core.ApproveConsequential {
		t.Fatal("invalid settings applied")
	}
	if _, err := New(context.Background(), Dependencies{}, core.DefaultSettings()); err == nil {
		t.Fatal("missing dependencies accepted")
	}
}

func TestDeadProcessReplacedWithContinuity(t *testing.T) {
	h := newHarness(t)
	a := h.runTurn(nil, "one", "first")
	_ = a.Close() // the process died between turns
	h.c.Submit("two")
	b := h.nextAgent()
	if len(b.opts.Continuity) != 2 || b.opts.Continuity[1].Text != "first" {
		t.Fatalf("continuity %+v", b.opts.Continuity)
	}
	if ft := h.nextTurn(b); ft.text != "two" {
		t.Fatalf("turn %q", ft.text)
	}
}

func TestAgentErrors(t *testing.T) {
	t.Run("turn error", func(t *testing.T) {
		h := newHarness(t)
		h.c.Submit("one")
		a := h.nextAgent()
		ft := h.nextTurn(a)
		h.finish(ft, agent.Result{}, &agent.TurnError{Subtype: "error", Message: "rate limited"})
		evs := h.untilState(core.StateError)
		if seq(evs) != "user_message state:thinking error state:error" || evs[2].Text != "Claude failed: rate limited" {
			t.Fatalf("events %s (%q)", seq(evs), evs[2].Text)
		}
		h.c.Submit("again") // not busy any more; the warm process is reused
		if ft := h.nextTurn(a); ft.text != "again" {
			t.Fatalf("turn %q", ft.text)
		}
	})
	t.Run("process dies mid turn", func(t *testing.T) {
		h := newHarness(t)
		h.c.Submit("one")
		a := h.nextAgent()
		h.nextTurn(a)
		_ = a.Close()
		evs := h.untilState(core.StateError)
		if evs[len(evs)-2].Text != "Claude stopped unexpectedly" {
			t.Fatalf("events %s", seq(evs))
		}
		h.c.Submit("again")
		if b := h.nextAgent(); b == a {
			t.Fatal("dead process reused")
		}
	})
	t.Run("start fails", func(t *testing.T) {
		h := newHarness(t)
		h.agentErr = errBoom
		h.c.Submit("one")
		evs := h.untilState(core.StateError)
		if evs[len(evs)-2].Text != "Couldn't start Claude: boom" {
			t.Fatalf("events %s", seq(evs))
		}
	})
}

func TestCancelWhileThinking(t *testing.T) {
	h := newHarness(t)
	h.c.Submit("one")
	a := h.nextAgent()
	ft := h.nextTurn(a)
	h.c.Cancel()
	evs := h.untilState(core.StateIdle)
	if seq(evs) != "user_message state:thinking turn_done state:idle" || !evs[2].Usage.Cancelled || evs[3].Text != "cancelled" {
		t.Fatalf("events %s", seq(evs))
	}
	h.turnReturned(ft)
	if ft.ctx.Err() == nil {
		t.Fatal("Claude turn not interrupted")
	}
	h.c.Cancel() // idle: nothing
	if r := h.result(h.call(a, "late", "click")); r.err != nil || text(r.res) != noTaskText {
		t.Fatalf("call after cancel: %+v", r)
	}
	h.wantEffects()
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("events after cancel %v", kinds(q))
	}
}

func TestCancelWhileActingReleasesInput(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	h.tools.setBlock("click", block, false)
	h.c.Submit("one")
	a := h.nextAgent()
	h.nextTurn(a)
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	resets := h.tools.resetCount()
	h.c.Cancel()
	evs := h.untilState(core.StateIdle)
	if !strings.HasSuffix(seq(evs), "turn_done state:idle") {
		t.Fatalf("events %s", seq(evs))
	}
	if r := h.result(out); text(r.res) != cancelledText || !r.res.IsError {
		t.Fatalf("cancelled call %+v", r)
	}
	close(block)
	h.wantEffects()
	eventually(t, "ReleaseAll", func() bool { return h.input.count() == 1 })
	eventually(t, "annotations cleared", func() bool { return h.overlay.clears.Load() > 0 })
	if h.tools.resetCount() <= resets {
		t.Fatal("grounding not reset on cancel")
	}
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("stale events %v", kinds(q))
	}
}

// An interrupted earlier Claude Turn on the warm process must not act inside the next turn.
func TestOldTurnCannotInjectIntoNextTurn(t *testing.T) {
	h := newHarness(t)
	hold := make(chan struct{})
	h.agentHook = func(a *fakeAgent) { a.hold = hold }
	h.c.Submit("one")
	a := h.nextAgent()
	ft1 := h.nextTurn(a)
	h.c.Cancel()
	h.untilState(core.StateIdle)
	h.c.Submit("two")
	h.untilState(core.StateThinking)
	h.noTurn(a, 30*time.Millisecond) // waits for the interrupted Turn
	if r := h.result(h.call(a, "x", "click")); r.err != nil || text(r.res) != noTaskText {
		t.Fatalf("call from the interrupted turn: %+v", r)
	}
	close(hold)
	h.turnReturned(ft1)
	ft2 := h.nextTurn(a)
	if ft2.text != "two" {
		t.Fatalf("turn %q", ft2.text)
	}
	if r := h.result(h.call(a, "y", "click")); r.res.IsError {
		t.Fatalf("call in the new turn: %+v", r)
	}
	h.wantEffects("click")
}

func TestCloseCancelsAndReleases(t *testing.T) {
	h := newHarness(t)
	block := make(chan struct{})
	h.tools.setBlock("click", block, false)
	h.c.Submit("one")
	a := h.nextAgent()
	h.nextTurn(a)
	out := h.call(a, "r1", "click")
	<-h.tools.runs
	if err := h.c.Close(); err != nil {
		t.Fatal(err)
	}
	if r := h.result(out); !r.res.IsError {
		t.Fatalf("call after close %+v", r)
	}
	if h.input.count() != 1 || a.closes.Load() == 0 {
		t.Fatalf("release %d closes %d", h.input.count(), a.closes.Load())
	}
	h.c.Submit("after")
	h.c.Listen()
	if _, err := h.c.CallTool(context.Background(), mcp.CallParams{Name: "click", Session: a.opts.SessionCapability, RequestID: "z"}); err != ErrClosed {
		t.Fatalf("call after close: %v", err)
	}
	close(block)
}

func TestLostImageIsANoticeNotAReply(t *testing.T) {
	h := newHarness(t)
	_, ft := h.startTurn("look")
	h.emit(ft, agent.ImageLost{})
	if n := h.untilKind(core.EvNotice); n.Text != "Claude couldn't read a screenshot and goes on without it" {
		t.Fatalf("notice %q", n.Text)
	}
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role == core.RoleAssistant {
			t.Fatalf("saved as a reply: %q", m.Text)
		}
	}
}
