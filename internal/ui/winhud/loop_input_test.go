package winhud

import (
	"bytes"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

var loopExpiry = time.Date(2026, 12, 21, 12, 1, 0, 0, time.UTC)

func wantLoopAnswers(t *testing.T, r *loopRig, want ...loopAnswer) {
	t.Helper()
	if len(r.ctl.answers) != len(want) {
		t.Fatalf("answers %v, want %v", r.ctl.answers, want)
	}
	for i := range want {
		if r.ctl.answers[i] != want[i] {
			t.Fatalf("answers %v, want %v", r.ctl.answers, want)
		}
	}
}

func TestAllowAndDenyAnswerTheDisplayedQuestionOnce(t *testing.T) {
	for _, tc := range []struct {
		a     Action
		allow bool
	}{{ActionAllow, true}, {ActionDeny, false}} {
		r := newLoopRig(t, loopWaiting("q1", loopExpiry))
		tg := r.button(t, tc.a)
		r.click(tg)
		wantLoopAnswers(t, r, loopAnswer{"q1", tc.allow})
		r.click(tg)
		wantLoopAnswers(t, r, loopAnswer{"q1", tc.allow})
		r.noFailures(t)
	}
}

func TestClickActsInSettleNotInTheWindowProcedure(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	in := r.button(t, ActionAllow).ops.(*loopSurface).in
	in(pointerDown, 2, 2, r.plat.stamp())
	in(pointerUp, 2, 2, r.plat.stamp())
	wantLoopAnswers(t, r)
	r.l.settle()
	wantLoopAnswers(t, r, loopAnswer{"q1", true})
}

func TestAnswerRechecksTheControllersPendingQuestion(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	r.ctl.status.Pending = &core.Approval{ID: "q2"} // replaced, its event not yet applied
	r.click(tg)
	r.ctl.status = loopWaiting("q1", loopExpiry)
	r.ctl.status.State = core.StateActing // the same question, but no longer waiting
	r.click(tg)
	r.ctl.status.Pending = nil
	r.ctl.status.State = core.StateWaiting
	r.click(tg)
	wantLoopAnswers(t, r)
	r.ctl.status = loopWaiting("q1", loopExpiry)
	r.click(tg)
	wantLoopAnswers(t, r, loopAnswer{"q1", true})
}

func TestGuardSpanningAClickVoidsIt(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	r.input(tg, pointerDown, 2, 2)
	r.ov.guard(true)
	r.l.settle()
	r.ov.guard(false)
	r.l.settle()
	r.input(tg, pointerUp, 2, 2)
	wantLoopAnswers(t, r)
	// A guard between the release and settle voids the completed click too.
	in := tg.ops.(*loopSurface).in
	in(pointerDown, 2, 2, r.plat.stamp())
	in(pointerUp, 2, 2, r.plat.stamp())
	r.ov.guard(true)
	r.l.settle()
	r.ov.guard(false)
	r.l.settle()
	wantLoopAnswers(t, r)
	// A deliberate click afterwards works.
	r.click(tg)
	wantLoopAnswers(t, r, loopAnswer{"q1", true})
}

func TestInputDuringAGuardIsIgnored(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	r.ov.guard(true)
	r.l.settle()
	r.click(tg)
	r.input(tg, pointerMove, 2, 2)
	if r.l.hover != nil {
		t.Fatal("hover during a guard")
	}
	wantLoopAnswers(t, r)
}

func TestInputQueuedBeforeAGuardEdgeIsDropped(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	down, up := r.plat.stamp(), r.plat.stamp()
	r.ov.guard(true)
	r.l.settle()
	r.ov.guard(false)
	r.l.settle()
	in := tg.ops.(*loopSurface).in
	in(pointerDown, 2, 2, down)
	in(pointerUp, 2, 2, up)
	r.l.settle()
	wantLoopAnswers(t, r)
}

func TestInputQueuedForAReusedWindowIsDropped(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	down, up := r.plat.stamp(), r.plat.stamp()
	// q1 is resolved and q2 asked before the queued messages are handled: the same window now
	// stands for q2's Allow.
	r.ctl.status = loopWaiting("q2", loopExpiry)
	r.event(core.Event{Kind: core.EvApprovalResolved, Approval: &core.Approval{ID: "q1"}},
		core.Event{Kind: core.EvState, State: core.StateActing},
		core.Event{Kind: core.EvState, State: core.StateWaiting}, loopApprovalEvent(r.ctl.status))
	if r.button(t, ActionAllow) != tg || tg.t.ApprovalID != "q2" {
		t.Fatalf("window not reused for q2 (bound to %q)", tg.t.ApprovalID)
	}
	in := tg.ops.(*loopSurface).in
	in(pointerDown, 2, 2, down)
	in(pointerUp, 2, 2, up)
	r.l.settle()
	wantLoopAnswers(t, r)
	r.clock.advance(time.Second)
	r.click(tg)
	wantLoopAnswers(t, r, loopAnswer{"q2", true})
}

func TestPressOnAReplacedQuestionNeverAnswers(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	r.input(tg, pointerDown, 2, 2)
	r.ctl.status = loopWaiting("q2", loopExpiry)
	r.event(core.Event{Kind: core.EvApprovalResolved, Approval: &core.Approval{ID: "q1"}},
		core.Event{Kind: core.EvState, State: core.StateActing},
		core.Event{Kind: core.EvState, State: core.StateWaiting}, loopApprovalEvent(r.ctl.status))
	r.input(r.button(t, ActionAllow), pointerUp, 2, 2)
	wantLoopAnswers(t, r)
}

func TestReleaseElsewhereOrAfterLeavingIsNoClick(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	allow, deny := r.button(t, ActionAllow), r.button(t, ActionDeny)
	r.input(allow, pointerDown, 2, 2)
	r.input(deny, pointerUp, 2, 2)
	r.input(allow, pointerDown, 2, 2)
	r.input(allow, pointerLeave, 0, 0)
	r.input(allow, pointerUp, 2, 2)
	r.input(allow, pointerDown, 2, 2)
	r.input(allow, pointerUp, allow.at.w(), 2)
	r.input(allow, pointerUp, -1, 2)
	wantLoopAnswers(t, r)
}

func TestExpiredQuestionIsNeverAnswered(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	r.clock.t = loopExpiry
	r.l.timer()
	r.l.settle()
	r.click(tg)
	wantLoopAnswers(t, r)
}

func TestStopResumeAndClose(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	r.click(r.button(t, ActionStop))
	if r.ctl.cancels != 1 {
		t.Fatalf("Stop cancelled %d times", r.ctl.cancels)
	}
	r = newLoopRig(t, core.Status{State: core.StatePaused})
	r.click(r.button(t, ActionResume))
	if r.ctl.resumes != 1 {
		t.Fatalf("Resume resumed %d times", r.ctl.resumes)
	}
	r = newLoopRig(t, core.Status{State: core.StateThinking})
	r.event(core.Event{Kind: core.EvError, Text: "Something broke"}, core.Event{Kind: core.EvState, State: core.StateError})
	r.click(r.button(t, ActionClose))
	if r.passive().visible {
		t.Fatal("Close left the capsule up")
	}
}

func TestHoverRepaintsOnlyItsButtonWithThePaintedHoverPixels(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	s := tg.ops.(*loopSurface)
	rest := bytes.Clone(s.pix)
	passive := r.passive().presents
	r.input(tg, pointerMove, 2, 2)
	if r.l.hover != tg || !r.l.model.View().Hovered {
		t.Fatal("moving over Allow did not hover it")
	}
	var full canvas
	if err := r.l.painter.fit(&full); err != nil {
		t.Fatal(err)
	}
	if err := r.l.painter.paint(&full, tg.t); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.pix, loopCut(t, &full, tg.at).pix) || bytes.Equal(s.pix, rest) {
		t.Fatal("the hovered window does not show the painted hover pixels")
	}
	if r.passive().presents != passive {
		t.Fatal("hover presented the whole capsule")
	}
	r.input(tg, pointerLeave, 0, 0)
	if r.l.hover != nil || r.l.model.View().Hovered || !bytes.Equal(s.pix, rest) {
		t.Fatal("leaving did not restore the button at rest")
	}
	// A guard ends hover at once.
	r.input(tg, pointerMove, 2, 2)
	r.ov.guard(true)
	r.l.settle()
	if r.l.hover != nil || !bytes.Equal(s.pix, rest) {
		t.Fatal("hover survived a guard")
	}
}

func TestStampsAcrossLongUptimeAndTheDWORDWrap(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	tg := r.button(t, ActionAllow)
	// 30 days without a guard or a rebind: past the 24.8 days a signed 32-bit difference
	// spans, clicks still count.
	r.plat.clock += 30 * 24 * uint64(time.Hour/time.Millisecond)
	r.ctl.status = loopWaiting("q1", loopExpiry)
	r.clock.t = loopExpiry.Add(-time.Second)
	r.click(tg)
	wantLoopAnswers(t, r, loopAnswer{"q1", true})

	// Across the DWORD wrap: the stamp's low bits restart near zero.
	r.plat.clock = 1<<32 - 1
	if got := stampTime(r.plat.clock, uint32(r.plat.clock)); got != r.plat.clock {
		t.Fatalf("stamp now read as %d", got)
	}
	r.plat.clock = 1<<32 + 5
	if got := stampTime(r.plat.clock, 1<<32-3); got != 1<<32-3 {
		t.Fatalf("a stamp from before the wrap read as %d", got)
	}
	if got := stampTime(r.plat.clock, 5); got != 1<<32+5 {
		t.Fatalf("a stamp after the wrap read as %d", got)
	}
	// A stamp ahead of the clock (never sent by Windows) is ancient, not new.
	r.plat.clock = 100
	if got := stampTime(r.plat.clock, 200); got != 0 {
		t.Fatalf("a future stamp read as %d", got)
	}
}

func TestStopFromAnEarlierTurnNeverStopsALaterOne(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	stop := r.button(t, ActionStop)
	r.input(stop, pointerDown, 2, 2)
	turn := r.l.model.View().Turn
	r.event(core.Event{Kind: core.EvState, State: core.StateThinking, Turn: turn + 1})
	if r.l.model.View().Turn != turn+1 {
		t.Fatalf("setup: the model stayed on turn %d", r.l.model.View().Turn)
	}
	r.input(r.button(t, ActionStop), pointerUp, 2, 2)
	if r.ctl.cancels != 0 {
		t.Fatal("a Stop pressed in one turn stopped the next")
	}
}

func TestQueuedStopOrResumeRechecksTheController(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	r.ctl.status.State = core.StateIdle // the turn ended; its events are not applied yet
	r.click(r.button(t, ActionStop))
	if r.ctl.cancels != 0 {
		t.Fatal("Stop cancelled a turn the controller had already ended")
	}
	r = newLoopRig(t, core.Status{State: core.StatePaused})
	r.ctl.status.State = core.StateActing // already resumed
	r.click(r.button(t, ActionResume))
	if r.ctl.resumes != 0 {
		t.Fatal("Resume resumed a turn that was no longer paused")
	}
	r = newLoopRig(t, core.Status{State: core.StateThinking})
	r.ctl.status.Conversation.ID = "another" // a new conversation the HUD has not seen yet
	r.click(r.button(t, ActionStop))
	if r.ctl.cancels != 0 {
		t.Fatal("Stop acted on another conversation")
	}
}
