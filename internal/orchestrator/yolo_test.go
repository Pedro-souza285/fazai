package orchestrator

// Yolo (ApproveYolo) asks for nothing, not even run_command's mandatory approval. It still
// records every step, and takeover, cancel and the watcher requirement behave exactly as in
// the other modes.

import (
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

// Switching to yolo mid-turn takes effect on the next call; a call already answered keeps its
// resolution.
func TestYoloSwitchMidTurn(t *testing.T) {
	h := newHarness(t) // consequential default
	a, ft := h.startTurn("send it")
	out := h.call(a, "r1", "send")
	ap := h.untilKind(core.EvApprovalRequested).Approval
	h.c.Answer(ap.ID, true)
	if r := h.result(out); r.err != nil || r.res.IsError {
		t.Fatalf("call %+v", r)
	}
	set := h.c.Settings()
	set.Approvals = core.ApproveYolo
	if err := h.c.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	h.untilKind(core.EvSettings)
	out2 := h.call(a, "r2", "command")
	evs := h.until(func(e core.Event) bool {
		return e.Kind == core.EvApprovalRequested || e.Kind == core.EvStepStarted
	})
	if last := evs[len(evs)-1]; last.Kind != core.EvStepStarted {
		t.Fatalf("yolo mid-turn still asked: %s", seq(evs))
	}
	if r := h.result(out2); r.err != nil || r.res.IsError {
		t.Fatalf("call %+v", r)
	}
	h.wantEffects("send", "command")
	h.finish(ft, agent.Result{}, nil)
	h.untilState(core.StateDone)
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
