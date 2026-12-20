package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	wantForbiddenStepTool  = "forbidden"
	wantForbiddenStepTitle = "Blocking a forbidden tool"
	wantForbiddenStepError = "Tool access is limited to fazai"
	wantForbiddenError     = "Claude tried to use a forbidden tool, so fazai stopped it"
)

type forbiddenResult struct {
	res agent.Result
	err error
}

type forbiddenTurn struct {
	fn  func(agent.Event)
	res chan forbiddenResult
	out chan struct{}
}

func (ft *forbiddenTurn) emit(ev agent.Event) { ft.fn(ev) }

func (ft *forbiddenTurn) finish(res agent.Result, err error) {
	ft.res <- forbiddenResult{res: res, err: err}
}

func (ft *forbiddenTurn) returned(t *testing.T) {
	t.Helper()
	select {
	case <-ft.out:
	case <-time.After(waitFor):
		t.Fatal("agent turn did not return")
	}
}

type forbiddenSession struct {
	opts       agent.Options
	turns      chan *forbiddenTurn
	done       chan struct{}
	once       sync.Once
	inited     atomic.Bool
	closes     atomic.Int32
	cancelSeen chan struct{}
	cancelGate chan struct{}
}

func newForbiddenSession(opts agent.Options) *forbiddenSession {
	return &forbiddenSession{opts: opts, turns: make(chan *forbiddenTurn, 8), done: make(chan struct{})}
}

func (s *forbiddenSession) Turn(ctx context.Context, _ string, fn func(agent.Event)) (agent.Result, error) {
	if s.inited.CompareAndSwap(false, true) && s.opts.OnInit != nil {
		in := agent.Init{Tools: fakeCanonicalInventory()}
		if s.opts.Kind != core.AgentClaude {
			in.Capabilities = []string{"fazai"}
		}
		if err := s.opts.OnInit(in); err != nil {
			_ = s.Close()
			return agent.Result{}, agent.ErrClosed
		}
	}
	ft := &forbiddenTurn{fn: fn, res: make(chan forbiddenResult, 1), out: make(chan struct{})}
	defer close(ft.out)
	s.turns <- ft
	select {
	case r := <-ft.res:
		return r.res, r.err
	case <-ctx.Done():
		if s.cancelSeen != nil {
			select {
			case s.cancelSeen <- struct{}{}:
			default:
			}
		}
		if s.cancelGate != nil {
			<-s.cancelGate
		}
		return agent.Result{Cancelled: true}, nil
	}
}

func (s *forbiddenSession) Done() <-chan struct{} { return s.done }

func (s *forbiddenSession) Spent() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *forbiddenSession) Close() error {
	s.closes.Add(1)
	s.once.Do(func() { close(s.done) })
	return nil
}

func (s *forbiddenSession) nextTurn(t *testing.T) *forbiddenTurn {
	t.Helper()
	select {
	case ft := <-s.turns:
		return ft
	case <-time.After(waitFor):
		t.Fatal("no forbidden-test agent turn started")
	}
	return nil
}

type forbiddenFactory struct {
	sessions chan *forbiddenSession
	opts     chan agent.Options
	hook     func(*forbiddenSession)
}

func newForbiddenHarness(t *testing.T, extra ...option) (*harness, *forbiddenFactory) {
	t.Helper()
	f := &forbiddenFactory{sessions: make(chan *forbiddenSession, 8), opts: make(chan agent.Options, 8)}
	all := append([]option{withDeps(func(d *Dependencies) {
		d.NewAgent = func(_ context.Context, o agent.Options) (AgentSession, error) {
			f.opts <- o
			s := newForbiddenSession(o)
			if f.hook != nil {
				f.hook(s)
			}
			f.sessions <- s
			return s, nil
		}
	})}, extra...)
	return newHarness(t, all...), f
}

func (f *forbiddenFactory) nextSession(t *testing.T) *forbiddenSession {
	t.Helper()
	select {
	case s := <-f.sessions:
		return s
	case <-time.After(waitFor):
		t.Fatal("no forbidden-test agent session started")
	}
	return nil
}

func (f *forbiddenFactory) nextOptions(t *testing.T) agent.Options {
	t.Helper()
	select {
	case o := <-f.opts:
		return o
	case <-time.After(waitFor):
		t.Fatal("no forbidden-test agent factory call")
	}
	return agent.Options{}
}

func (f *forbiddenFactory) noSession(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-f.sessions:
		t.Fatal("unexpected replacement agent session")
	case <-time.After(d):
	}
}

// untilStateWithoutSession reads events until state, failing fast if a forbidden-tool error is
// incorrectly retried as a stale-model failure by starting a replacement session.
func (h *harness) untilStateWithoutSession(state core.State, f *forbiddenFactory) []core.Event {
	h.t.Helper()
	var seen []core.Event
	timeout := time.After(waitFor)
	for {
		select {
		case e := <-h.ev:
			seen = append(seen, e)
			if e.Kind == core.EvState && e.State == state {
				return seen
			}
		case <-f.sessions:
			h.t.Fatalf("forbidden handling incorrectly started a replacement session; events %s", seq(seen))
		case <-timeout:
			h.t.Fatalf("event not seen; got %v", kinds(seen))
		}
	}
}

func stepEvents(evs []core.Event) (started, finished []*core.Step) {
	for _, e := range evs {
		switch e.Kind {
		case core.EvStepStarted:
			started = append(started, e.Step)
		case core.EvStepFinished:
			finished = append(finished, e.Step)
		}
	}
	return started, finished
}

func countHistorySteps(h *harness) int {
	n := 0
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role == core.RoleStep {
			n++
		}
	}
	return n
}

func TestForbiddenToolRecordsOneSafeFailedStep(t *testing.T) {
	clk := &clock{t: time.Unix(3000, 0)}
	h, f := newForbiddenHarness(t,
		withDeps(func(d *Dependencies) { d.Now = clk.now }),
		withSettings(func(s *core.Settings) {
			s.Model = "missing-model"
			s.Approvals = core.ApproveEverything
		}),
	)
	h.c.Submit("do it")
	sess := f.nextSession(t)
	firstOpts := f.nextOptions(t)
	ft := sess.nextTurn(t)

	ft.emit(agent.ForbiddenTool{})
	ft.emit(agent.ForbiddenTool{}) // duplicate: still one recorded step
	rawChild := errors.New("raw child diagnostic with a tool name and secret details")
	ft.finish(agent.Result{}, errors.Join(agent.ErrForbiddenTool, &agent.ModelUnavailableError{Model: "missing-model", Err: rawChild}))
	evs := h.untilStateWithoutSession(core.StateError, f)

	want := "user_message state:thinking state:acting step_started step_finished:failed state:thinking error state:error"
	if got := seq(evs); got != want {
		t.Fatalf("events\n got %s\nwant %s", got, want)
	}
	var errText string
	for _, e := range evs {
		switch e.Kind {
		case core.EvError:
			errText = e.Text
		case core.EvApprovalRequested, core.EvApprovalResolved:
			t.Fatalf("forbidden step asked for approval: %s", seq(evs))
		}
	}
	if errText != wantForbiddenError || strings.Contains(errText, "raw child") || strings.Contains(errText, "secret") {
		t.Fatalf("terminal error %q", errText)
	}
	started, finished := stepEvents(evs)
	if len(started) != 1 || len(finished) != 1 {
		t.Fatalf("step events started %d finished %d", len(started), len(finished))
	}
	st, fin := started[0], finished[0]
	if st == fin {
		t.Fatal("started and finished events share the same step object")
	}
	if st.ID != "step-1-1" || fin.ID != st.ID || st.Tool != wantForbiddenStepTool || fin.Tool != wantForbiddenStepTool {
		t.Fatalf("step ids/tools started %+v finished %+v", st, fin)
	}
	if st.Title != wantForbiddenStepTitle || st.Status != core.StepRunning || st.Start.IsZero() || !st.End.IsZero() {
		t.Fatalf("started step %+v", st)
	}
	if fin.Title != wantForbiddenStepTitle || fin.Status != core.StepFailed || fin.Error != wantForbiddenStepError || fin.End.Before(fin.Start) {
		t.Fatalf("finished step %+v", fin)
	}
	if fin.Detail != "" || strings.Contains(fin.Error, "raw child") || strings.Contains(fin.Error, "secret") {
		t.Fatalf("forbidden step leaked diagnostics: %+v", fin)
	}

	status := h.c.Status()
	if len(status.Conversation.Messages) != 2 || status.Conversation.Messages[0].Role != core.RoleUser || status.Conversation.Messages[1].Role != core.RoleStep {
		t.Fatalf("history %+v", status.Conversation.Messages)
	}
	hist := status.Conversation.Messages[1].Step
	if hist == fin || hist.ID != fin.ID || hist.Status != core.StepFailed || hist.Error != wantForbiddenStepError {
		t.Fatalf("history step %+v versus event %+v", hist, fin)
	}
	h.wantEffects()
	if got := h.input.count(); got != 0 {
		t.Fatalf("forbidden step fabricated input release/effect count %d", got)
	}

	ft.emit(agent.ForbiddenTool{}) // stale after the terminal error: ignored
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("stale forbidden events: %v", kinds(q))
	}
	if got := countHistorySteps(h); got != 1 {
		t.Fatalf("stale callback appended a step; history steps %d", got)
	}
	if r := h.result(h.callCtx(context.Background(), firstOpts.SessionCapability, "old-call", "click")); r.err != ErrUnauthorized {
		t.Fatalf("old capability after forbidden tool: %+v", r)
	}

	h.c.Submit("again")
	fresh := f.nextSession(t)
	freshOpts := f.nextOptions(t)
	if fresh == sess || freshOpts.SessionCapability == firstOpts.SessionCapability {
		t.Fatal("next turn did not get a fresh session and capability")
	}
	var continuity []string
	for _, e := range freshOpts.Continuity {
		continuity = append(continuity, string(e.Role)+":"+e.Text)
	}
	wantContinuity := "user:do it|step:" + wantForbiddenStepTitle + " (failed) — " + wantForbiddenStepError
	if strings.Join(continuity, "|") != wantContinuity {
		t.Fatalf("continuity\n got %s\nwant %s", strings.Join(continuity, "|"), wantContinuity)
	}
	ft.emit(agent.ForbiddenTool{}) // stale callback from the old session during the fresh turn
	ft2 := fresh.nextTurn(t)
	ft2.finish(agent.Result{}, nil)
	h.untilState(core.StateDone)
	if got := countHistorySteps(h); got != 1 {
		t.Fatalf("stale callback during fresh turn appended a step; history steps %d", got)
	}
	eventually(t, "forbidden session closed", func() bool { return sess.closes.Load() > 0 })
	if got := sess.closes.Load(); got != 1 {
		t.Fatalf("forbidden session closed %d times, want once", got)
	}
}

func TestForbiddenToolRevokesAndCancelsAdmittedCall(t *testing.T) {
	h, f := newForbiddenHarness(t, withSettings(func(s *core.Settings) { s.Agent = core.AgentCodex }))
	h.c.Submit("run something")
	sess := f.nextSession(t)
	opts := f.nextOptions(t)
	ft := sess.nextTurn(t)
	out := h.callCtx(context.Background(), opts.SessionCapability, "r1", "command")
	req := h.untilKind(core.EvApprovalRequested)
	h.pendingCall(out)

	ft.emit(agent.ForbiddenTool{})
	eventually(t, "forbidden session closed", func() bool { return sess.closes.Load() > 0 })
	ft.finish(agent.Result{}, errors.Join(agent.ErrForbiddenTool, agent.ErrClosed))
	evs := h.untilStateWithoutSession(core.StateError, f)

	r := h.result(out)
	if r.err != nil || !r.res.IsError {
		t.Fatalf("admitted call after forbidden tool: %+v", r)
	}
	var resolved *core.Approval
	var errText string
	for _, e := range evs {
		switch e.Kind {
		case core.EvApprovalResolved:
			resolved = e.Approval
		case core.EvError:
			errText = e.Text
		}
	}
	if resolved == nil || resolved.ID != req.Approval.ID || resolved.Allowed == nil || *resolved.Allowed {
		t.Fatalf("pending approval not denied: %+v", resolved)
	}
	if want := "codex tried to use a forbidden tool, so fazai stopped it"; errText != want {
		t.Fatalf("terminal error %q, want %q", errText, want)
	}
	started, finished := stepEvents(evs)
	if len(started) != 1 || len(finished) != 2 {
		t.Fatalf("step events started %d finished %d", len(started), len(finished))
	}
	var forbiddenFinish, deniedFinish *core.Step
	for _, st := range finished {
		switch {
		case st.Tool == wantForbiddenStepTool:
			forbiddenFinish = st
		case st.Status == core.StepDenied:
			deniedFinish = st
		}
	}
	if started[0].Tool != wantForbiddenStepTool || forbiddenFinish == nil || forbiddenFinish.Status != core.StepFailed || deniedFinish == nil {
		t.Fatalf("forbidden step events started %+v finished %+v", started, finished)
	}
	h.wantEffects()
	select {
	case name := <-h.tools.runs:
		t.Fatalf("command effect started after forbidden tool: %s", name)
	default:
	}
	if r := h.result(h.callCtx(context.Background(), opts.SessionCapability, "r2", "command")); r.err != ErrUnauthorized {
		t.Fatalf("revoked capability accepted another call: %+v", r)
	}
	if got := sess.closes.Load(); got != 1 {
		t.Fatalf("forbidden session closed %d times, want once", got)
	}
}

func TestForbiddenToolEventOverridesWrongTerminalResult(t *testing.T) {
	cases := []struct {
		name string
		res  agent.Result
		err  error
	}{
		{name: "success", res: agent.Result{}},
		{name: "cancelled", res: agent.Result{Cancelled: true}},
		{name: "closed", err: agent.ErrClosed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newForbiddenHarness(t)
			h.c.Submit("do it")
			sess := f.nextSession(t)
			f.nextOptions(t)
			ft := sess.nextTurn(t)

			ft.emit(agent.ForbiddenTool{})
			ft.finish(tc.res, tc.err) // deliberately lacks ErrForbiddenTool: the event alone is decisive
			evs := h.untilStateWithoutSession(core.StateError, f)
			errText := ""
			for _, e := range evs {
				if e.Kind == core.EvError {
					errText = e.Text
				}
			}
			if errText != wantForbiddenError {
				t.Fatalf("terminal error %q, want %q", errText, wantForbiddenError)
			}
			started, finished := stepEvents(evs)
			if len(started) != 1 || len(finished) != 1 || countHistorySteps(h) != 1 {
				t.Fatalf("forbidden step counts started %d finished %d history %d", len(started), len(finished), countHistorySteps(h))
			}
		})
	}
}

func TestForbiddenToolPausedTerminatesAndResumeCannotContinue(t *testing.T) {
	h, f := newForbiddenHarness(t)
	cancelSeen := make(chan struct{}, 1)
	gate := make(chan struct{})
	var closeGate sync.Once
	release := func() { closeGate.Do(func() { close(gate) }) }
	t.Cleanup(release)
	f.hook = func(s *forbiddenSession) {
		s.cancelSeen = cancelSeen
		s.cancelGate = gate
	}

	h.c.Submit("pause security")
	sess := f.nextSession(t)
	f.nextOptions(t)
	ft := sess.nextTurn(t)
	h.c.Pause()
	h.untilState(core.StatePaused)

	h.c.Resume()
	select {
	case <-cancelSeen:
	case <-time.After(waitFor):
		t.Fatal("Resume did not interrupt the original turn")
	}
	f.noSession(t, 30*time.Millisecond) // the original turn is still gated, so Resume must wait
	ft.emit(agent.ForbiddenTool{})      // reported concurrently while Resume is waiting for old.done
	release()
	evs := h.untilStateWithoutSession(core.StateError, f)

	errText := ""
	for _, e := range evs {
		if e.Kind == core.EvError {
			errText = e.Text
		}
	}
	if errText != wantForbiddenError {
		t.Fatalf("terminal error %q, want %q", errText, wantForbiddenError)
	}
	started, finished := stepEvents(evs)
	if len(started) != 1 || len(finished) != 1 || countHistorySteps(h) != 1 {
		t.Fatalf("forbidden step counts started %d finished %d history %d", len(started), len(finished), countHistorySteps(h))
	}
	h.c.Resume()
	f.noSession(t, 30*time.Millisecond)
	if got := h.c.Status().State; got != core.StateError {
		t.Fatalf("state after forbidden pause %s, want %s", got, core.StateError)
	}
}

func TestForbiddenToolSentinelIsTerminal(t *testing.T) {
	h, f := newForbiddenHarness(t, withSettings(func(s *core.Settings) { s.Model = "missing-model" }))
	h.c.Submit("do it")
	sess := f.nextSession(t)
	opts := f.nextOptions(t)
	ft := sess.nextTurn(t)

	// Even if a broken adapter returns the security sentinel without its mandatory event,
	// it must never be reclassified as a retryable stale model or keep its capability.
	modelErr := &agent.ModelUnavailableError{Model: "missing-model", Err: errors.New("model not found")}
	ft.finish(agent.Result{}, errors.Join(agent.ErrForbiddenTool, modelErr))
	evs := h.untilStateWithoutSession(core.StateError, f)
	errText := ""
	for _, e := range evs {
		if e.Kind == core.EvError {
			errText = e.Text
		}
	}
	if errText != wantForbiddenError {
		t.Fatalf("terminal error %q, want %q", errText, wantForbiddenError)
	}
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("events after sentinel error: %v", kinds(q))
	}
	if r := h.result(h.callCtx(context.Background(), opts.SessionCapability, "old", "click")); r.err != ErrUnauthorized {
		t.Fatalf("sentinel session capability survived: %+v", r)
	}
	h.c.Submit("again")
	fresh := f.nextSession(t)
	freshOpts := f.nextOptions(t)
	if fresh == sess || freshOpts.SessionCapability == opts.SessionCapability {
		t.Fatal("sentinel session was reused")
	}
	ft2 := fresh.nextTurn(t)
	ft2.finish(agent.Result{}, nil)
	h.untilState(core.StateDone)
}

func TestForbiddenToolStaleCallbackAfterCancelRecordsNothing(t *testing.T) {
	h, f := newForbiddenHarness(t)
	h.c.Submit("cancel me")
	sess := f.nextSession(t)
	f.nextOptions(t)
	ft := sess.nextTurn(t)
	h.c.Cancel()
	evs := h.untilState(core.StateIdle)
	if seq(evs) != "user_message state:thinking turn_done state:idle" {
		t.Fatalf("cancel events %s", seq(evs))
	}
	ft.returned(t)

	ft.emit(agent.ForbiddenTool{})
	if q := h.quiet(30 * time.Millisecond); len(kinds(q)) != 0 {
		t.Fatalf("cancelled stale callback emitted %v", kinds(q))
	}
	if got := countHistorySteps(h); got != 0 {
		t.Fatalf("cancelled stale callback appended %d steps", got)
	}
}
