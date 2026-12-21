package orchestrator

// Yolo (ApproveYolo) asks for nothing, not even run_command's mandatory approval. It still
// records every step, and takeover, cancel and the watcher requirement behave exactly as in
// the other modes.

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

// mustRun waits for the named tool's Run to start, bounded by waitFor.
func (h *harness) mustRun(t *testing.T, name string) {
	t.Helper()
	select {
	case <-h.tools.runs:
	case <-time.After(waitFor):
		t.Fatalf("%s run never started", name)
	}
}

func TestYoloNeverAsks(t *testing.T) {
	cases := []struct {
		mode core.ApprovalMode
		tool string
		asks bool
	}{
		{core.ApproveYolo, "command", false},
		{core.ApproveYolo, "send", false},
		{core.ApproveYolo, "click", false},
		{core.ApproveYolo, "screenshot", false},
		// The earlier modes are unchanged: "nothing" still asks for a command.
		{core.ApproveNothing, "command", true},
		{core.ApproveNothing, "send", false},
		{core.ApproveConsequential, "send", true},
		{core.ApproveConsequential, "click", false},
		{core.ApproveEverything, "click", true},
		{core.ApproveEverything, "screenshot", false},
	}
	for _, tc := range cases {
		t.Run(string(tc.mode)+"/"+tc.tool, func(t *testing.T) {
			h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = tc.mode }))
			a, ft := h.startTurn("q")
			out := h.call(a, "r1", tc.tool)
			evs := h.until(func(e core.Event) bool {
				return e.Kind == core.EvApprovalRequested || e.Kind == core.EvStepStarted
			})
			last := evs[len(evs)-1]
			if got := last.Kind == core.EvApprovalRequested; got != tc.asks {
				t.Fatalf("asked %v, want %v (events %s)", got, tc.asks, seq(evs))
			}
			if tc.asks {
				h.c.Answer(last.Approval.ID, true)
			}
			if r := h.result(out); r.err != nil || r.res.IsError {
				t.Fatalf("call %+v", r)
			}
			h.wantEffects(tc.tool)
			h.finish(ft, agent.Result{}, nil)
			h.untilState(core.StateDone)
		})
	}
}

// Skipping approvals must not skip history: a yolo step is published and recorded like any other.
func TestYoloStillRecordsSteps(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = core.ApproveYolo }))
	a, ft := h.startTurn("run it")
	out := h.call(a, "r1", "command")
	fin := h.untilKind(core.EvStepFinished)
	if fin.Step.Status != core.StepOK || fin.Step.Tool != "command" {
		t.Fatalf("step %+v", fin.Step)
	}
	if r := h.result(out); r.err != nil || r.res.IsError {
		t.Fatalf("call %+v", r)
	}
	h.finish(ft, agent.Result{}, nil)
	evs := h.untilState(core.StateDone)
	var usage *core.Usage
	for i := range evs {
		if evs[i].Kind == core.EvTurnDone {
			usage = evs[i].Usage
		}
	}
	if usage == nil || usage.Steps != 1 {
		t.Fatalf("usage %+v, want 1 step", usage)
	}
	steps := 0
	for _, m := range h.c.Status().Conversation.Messages {
		if m.Role != core.RoleStep {
			continue
		}
		steps++
		if m.Step == nil || m.Step.Tool != "command" || m.Step.Status != core.StepOK {
			t.Fatalf("recorded step %+v", m.Step)
		}
	}
	if steps != 1 {
		t.Fatalf("%d recorded steps, want 1", steps)
	}
}

// withApprovals returns the current settings with only the approval mode replaced.
func (h *harness) withApprovals(m core.ApprovalMode) core.Settings {
	set := h.c.Settings()
	set.Approvals = m
	return set
}

// wantYoloRefused checks that turning yolo on is refused and leaves the settings alone.
func (h *harness) wantYoloRefused(t *testing.T) {
	t.Helper()
	before := h.c.Settings()
	if err := h.c.UpdateSettings(h.withApprovals(core.ApproveYolo)); !errors.Is(err, ErrYoloDuringTurn) {
		t.Fatalf("yolo during a turn: error %v, want ErrYoloDuringTurn", err)
	}
	if got := h.c.Settings(); got != before {
		t.Fatalf("refused update changed the settings to %+v, want %+v", got, before)
	}
}

// Turning yolo on mid-turn is refused: the running turn keeps asking as it did when the user
// started it.
func TestYoloSwitchMidTurn(t *testing.T) {
	h := newHarness(t) // consequential default
	a, ft := h.startTurn("send it")
	h.wantYoloRefused(t)
	out := h.call(a, "r1", "command")
	evs := h.until(func(e core.Event) bool {
		return e.Kind == core.EvApprovalRequested || e.Kind == core.EvStepStarted
	})
	last := evs[len(evs)-1]
	if last.Kind != core.EvApprovalRequested {
		t.Fatalf("command ran without asking after a refused switch: %s", seq(evs))
	}
	h.c.Answer(last.Approval.ID, false)
	h.result(out)
	h.wantEffects()
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

// A refused update is refused whole: the other fields it carries are not applied, and nothing
// is announced, probed, restarted or saved.
func TestYoloRefusedMidTurnHasNoSideEffects(t *testing.T) {
	for _, mode := range []core.ApprovalMode{core.ApproveConsequential, core.ApproveEverything, core.ApproveNothing} {
		t.Run(string(mode), func(t *testing.T) {
			fst := newFakeStore()
			fc := newFakeChecker()
			h := newHarness(t, withStore(fst), withChecker(fc), withSettings(func(s *core.Settings) { s.Approvals = mode }))
			before := h.c.Settings()
			a, ft := h.startTurn("q")

			set := h.withApprovals(core.ApproveYolo)
			set.Agent = core.AgentCodex
			set.Model = "other-model"
			set.Effort = "low"
			set.NeedTakeover = !before.NeedTakeover
			set.ContinueWithin = before.ContinueWithin + time.Minute
			set.Language = "pt-BR"
			set.ShowOverlay = !before.ShowOverlay
			set.HUDEdge = "bottom"
			set.SpeakReplies = !before.SpeakReplies
			if err := h.c.UpdateSettings(set); !errors.Is(err, ErrYoloDuringTurn) {
				t.Fatalf("yolo during a turn: error %v, want ErrYoloDuringTurn", err)
			}
			if got := h.c.Settings(); got != before {
				t.Fatalf("settings %+v, want %+v", got, before)
			}
			if got := h.c.Status().Settings; got != before {
				t.Fatalf("status settings %+v, want %+v", got, before)
			}

			// Events are ordered, so anything the update published comes before the turn's end.
			h.finish(ft, agent.Result{}, nil)
			for _, e := range h.untilState(core.StateDone) {
				switch e.Kind {
				case core.EvSettings, core.EvHealth, core.EvNotice, core.EvError:
					t.Fatalf("refused update published %s", e.Kind)
				}
			}
			// The selection is unchanged too: the follow-up runs on the same process.
			h.c.Submit("again")
			h.finish(h.nextTurn(a), agent.Result{}, nil)
			h.untilState(core.StateDone)

			// Close flushes the store and joins the probes, so these counts are final. No event is
			// read from here on, so nothing Close does can reach the event check above.
			if err := h.c.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			fst.set(func(s *fakeStore) {
				if len(s.settings) != 0 {
					t.Errorf("refused update saved %+v", s.settings)
				}
			})
			if n := fc.count.Load(); n != 0 {
				t.Errorf("refused update started %d health probes", n)
			}
		})
	}
}

// A turn is active from its first moment to its last, whatever it is waiting for.
func TestYoloRefusedInEveryActiveState(t *testing.T) {
	cases := []struct {
		state core.State
		enter func(*testing.T, *harness)
	}{
		{core.StateListening, func(_ *testing.T, h *harness) {
			h.setVoice(newFakeDict("x"), nil, nil)
			h.c.Listen()
			h.started()
		}},
		{core.StateTranscribing, func(t *testing.T, h *harness) {
			d := newFakeDict("x")
			d.finishGate = make(chan struct{}) // Hex holds the transcript back
			t.Cleanup(func() { close(d.finishGate) })
			h.setVoice(d, nil, nil)
			h.c.Listen()
			h.started()
			h.c.StopListening()
		}},
		{core.StateThinking, func(_ *testing.T, h *harness) { h.startTurn("q") }},
		{core.StateWaiting, func(_ *testing.T, h *harness) {
			a, _ := h.startTurn("q")
			h.call(a, "r1", "command")
			h.untilKind(core.EvApprovalRequested)
		}},
		{core.StateActing, func(t *testing.T, h *harness) {
			block := make(chan struct{})
			t.Cleanup(func() { close(block) })
			h.tools.setBlock("click", block, false)
			a, _ := h.startTurn("q")
			h.call(a, "r1", "click")
			h.mustRun(t, "click")
		}},
		{core.StatePaused, func(_ *testing.T, h *harness) {
			h.startTurn("q")
			h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
		}},
	}
	for _, tc := range cases {
		t.Run(string(tc.state), func(t *testing.T) {
			h := newHarness(t)
			tc.enter(t, h)
			before := h.c.Status()
			if before.State != tc.state {
				t.Fatalf("state %s, want %s", before.State, tc.state)
			}
			h.wantYoloRefused(t)
			after := h.c.Status()
			if after.State != before.State || (after.Pending == nil) != (before.Pending == nil) {
				t.Fatalf("refused update moved the turn from %s to %s", before.State, after.State)
			}
			// Once the turn is over the same change goes through.
			h.c.Cancel()
			if err := h.c.UpdateSettings(h.withApprovals(core.ApproveYolo)); err != nil {
				t.Errorf("yolo after the turn was cancelled: %v", err)
			}
		})
	}
}

// With yolo already on, a turn neither blocks other settings nor turning yolo off; turning it
// back on has to wait like any other switch to yolo.
func TestYoloChangesAllowedMidTurn(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = core.ApproveYolo }))
	a, ft := h.startTurn("q")
	set := h.c.Settings()
	set.HUDEdge = "bottom"
	set.Language = "pt-BR"
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatalf("unrelated change with yolo on: %v", err)
	}
	if got := h.c.Settings(); got != set {
		t.Fatalf("settings %+v, want %+v", got, set)
	}
	if err := h.c.UpdateSettings(h.withApprovals(core.ApproveConsequential)); err != nil {
		t.Fatalf("turning yolo off: %v", err)
	}
	h.wantYoloRefused(t)
	out := h.call(a, "r1", "command")
	evs := h.until(func(e core.Event) bool {
		return e.Kind == core.EvApprovalRequested || e.Kind == core.EvStepStarted
	})
	last := evs[len(evs)-1]
	if last.Kind != core.EvApprovalRequested {
		t.Fatalf("command ran without asking after yolo was turned off: %s", seq(evs))
	}
	h.c.Answer(last.Approval.ID, false)
	h.result(out)
	h.wantEffects()
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
}

// Between turns yolo can be turned on, is announced and saved, and applies to the next turn.
func TestYoloEnabledWhenIdle(t *testing.T) {
	fst := newFakeStore()
	h := newHarness(t, withStore(fst))
	enable := func(when string) {
		t.Helper()
		if err := h.c.UpdateSettings(h.withApprovals(core.ApproveYolo)); err != nil {
			t.Fatalf("yolo %s: %v", when, err)
		}
		h.untilKind(core.EvSettings)
	}
	enable("before any turn")
	if err := h.c.UpdateSettings(h.withApprovals(core.ApproveConsequential)); err != nil {
		t.Fatal(err)
	}
	h.untilKind(core.EvSettings)
	a, ft := h.startTurn("q")
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	enable("after a finished turn")

	h.c.Submit("run it")
	ft = h.nextTurn(a)
	if r := h.result(h.call(a, "r1", "command")); r.err != nil || r.res.IsError {
		t.Fatalf("call %+v", r)
	}
	h.wantEffects("command")
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
	if err := h.c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	fst.set(func(s *fakeStore) {
		if n := len(s.settings); n == 0 || s.settings[n-1].Approvals != core.ApproveYolo {
			t.Errorf("saved settings %+v, want yolo last", s.settings)
		}
	})
}

// Callers that don't import this package recognize the refusal by its method, wrapped or not.
func TestYoloRefusalIsRecognizable(t *testing.T) {
	h := newHarness(t)
	h.startTurn("q")
	err := h.c.UpdateSettings(h.withApprovals(core.ApproveYolo))
	if !errors.Is(err, ErrYoloDuringTurn) {
		t.Fatalf("yolo during a turn: error %v, want ErrYoloDuringTurn", err)
	}
	if got, want := err.Error(), "Wait for the current turn to finish before turning on Yolo"; got != want {
		t.Errorf("refusal text %q, want %q", got, want)
	}
	wrapped := fmt.Errorf("save settings: %w", err)
	if !errors.Is(wrapped, ErrYoloDuringTurn) {
		t.Errorf("wrapped refusal %v is not ErrYoloDuringTurn", wrapped)
	}
	var idle interface{ YoloRequiresIdle() bool }
	if !errors.As(wrapped, &idle) || !idle.YoloRequiresIdle() {
		t.Errorf("wrapped refusal %v doesn't report YoloRequiresIdle", wrapped)
	}
}

// Yolo skips approvals only: a takeover pauses and later calls refuse, and Esc ends the turn.
func TestYoloTakeoverAndEscape(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = core.ApproveYolo }))
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("command", block, false)
	a, ft := h.startTurn("run it")
	out := h.call(a, "r1", "command")
	h.mustRun(t, "command")
	h.untilKind(core.EvStepStarted)

	h.c.HandleTakeover(takeover.Event{Kind: takeover.Pointer})
	if r := h.result(out); r.err != nil || text(r.res) != PausedText {
		t.Fatalf("in-flight yolo call %+v", r)
	}
	if st := h.c.Status(); st.State != core.StatePaused {
		t.Fatalf("state %s", st.State)
	}
	if r := h.result(h.call(a, "r2", "command")); r.err != nil || text(r.res) != PausedText {
		t.Fatalf("call while paused %+v", r)
	}
	h.c.HandleTakeover(takeover.Event{Kind: takeover.Escape})
	evs := h.untilState(core.StateIdle)
	if !cancelledDone(evs) {
		t.Fatalf("events %s", seq(evs))
	}
	h.turnReturned(ft)
	h.wantEffects()
}

// cancelledDone reports whether evs ends with a cancelled TurnDone followed by idle.
func cancelledDone(evs []core.Event) bool {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == core.EvTurnDone {
			return evs[i].Usage.Cancelled && evs[len(evs)-1].State == core.StateIdle
		}
	}
	return false
}

func TestYoloCancelStillStops(t *testing.T) {
	h := newHarness(t, withSettings(func(s *core.Settings) { s.Approvals = core.ApproveYolo }))
	block := make(chan struct{})
	defer close(block)
	h.tools.setBlock("command", block, false)
	a, ft := h.startTurn("run it")
	out := h.call(a, "r1", "command")
	h.mustRun(t, "command")
	h.c.Cancel()
	if r := h.result(out); r.err != nil || !r.res.IsError || text(r.res) != cancelledText {
		t.Fatalf("cancelled yolo call %+v", r)
	}
	evs := h.untilState(core.StateIdle)
	if !cancelledDone(evs) {
		t.Fatalf("events %s", seq(evs))
	}
	h.turnReturned(ft)
	h.wantEffects()
}

// The watcher requirement is not an approval: yolo still refuses to act while it is down.
func TestYoloStillRequiresWatcher(t *testing.T) {
	h := newHarness(t, noWatcher, withSettings(func(s *core.Settings) { s.Approvals = core.ApproveYolo }))
	a, _ := h.startTurn("q")
	if r := h.result(h.call(a, "r1", "command")); r.err != nil || text(r.res) != watcherDownText {
		t.Fatalf("command without watcher %+v", r)
	}
	if r := h.result(h.call(a, "r2", "screenshot")); r.err != nil || r.res.IsError {
		t.Fatalf("screenshot %+v", r)
	}
	h.wantEffects("screenshot")
}
