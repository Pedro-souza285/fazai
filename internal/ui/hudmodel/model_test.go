package hudmodel_test

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

type testClock struct{ now time.Time }

func newClock() *testClock {
	return &testClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

type answerCall struct {
	id    string
	allow bool
}

type actionRecorder struct {
	submitted []string
	answers   []answerCall
	cancels   int
	resumes   int
}

func (a *actionRecorder) Submit(text string) { a.submitted = append(a.submitted, text) }
func (a *actionRecorder) Answer(id string, allow bool) {
	a.answers = append(a.answers, answerCall{id: id, allow: allow})
}
func (a *actionRecorder) Cancel() { a.cancels++ }
func (a *actionRecorder) Resume() { a.resumes++ }

func newModel() (*hudmodel.Model, *actionRecorder, *testClock) {
	clock := newClock()
	actions := &actionRecorder{}
	status := core.Status{State: core.StateIdle, Conversation: core.Conversation{ID: "c"}}
	return hudmodel.New(status, actions, clock.Now), actions, clock
}

func requestApproval(m *hudmodel.Model, id string, expires time.Time) {
	m.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: "c", Turn: 1, Approval: &core.Approval{ID: id, Expires: expires}})
}

func yoloTestModel(clock *testClock) *hudmodel.Model {
	status := core.Status{State: core.StateIdle, Conversation: core.Conversation{ID: "c"}, Settings: core.DefaultSettings()}
	status.Settings.Approvals = core.ApproveYolo
	return hudmodel.New(status, nil, clock.Now)
}

func TestYoloSeedsOnlyFromYoloApproval(t *testing.T) {
	for _, c := range []struct {
		mode core.ApprovalMode
		want bool
	}{
		{core.ApproveConsequential, false},
		{core.ApproveEverything, false},
		{core.ApproveNothing, false},
		{core.ApproveYolo, true},
	} {
		status := core.Status{State: core.StateIdle, Conversation: core.Conversation{ID: "c"}, Settings: core.DefaultSettings()}
		status.Settings.Approvals = c.mode
		m := hudmodel.New(status, nil, newClock().Now)
		if got := m.View().Yolo; got != c.want {
			t.Errorf("approvals %q: Yolo = %v, want %v", c.mode, got, c.want)
		}
	}
}

func TestSetYoloReportsVisibleModelChange(t *testing.T) {
	m, _, _ := newModel()
	off := m.View()
	if m.SetYolo(false) || m.View() != off {
		t.Fatal("duplicate yolo off reported or made a change")
	}
	if !m.SetYolo(true) {
		t.Fatal("turning yolo on did not report a change")
	}
	on := m.View()
	if !on.Yolo || on == off {
		t.Fatal("turning yolo on did not expose the change")
	}
	if m.SetYolo(true) || m.View() != on {
		t.Fatal("duplicate yolo on reported or made a change")
	}
	if !m.SetYolo(false) || m.View().Yolo || m.View() != off {
		t.Fatal("turning yolo off did not report and clear the change")
	}
}

func TestYoloChangesMidTurnAndPreservesNextTurn(t *testing.T) {
	m := yoloTestModel(newClock())
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateThinking})
	if view := m.View(); !view.Visible || !view.Yolo || view.HasDeadline {
		t.Fatalf("thinking view = %#v, want visible yolo without a deadline", view)
	}
	if !m.SetYolo(false) {
		t.Fatal("turning yolo off mid-turn did not report a change")
	}
	if view := m.View(); !view.Visible || view.Yolo || view.State != core.StateThinking || view.HasDeadline {
		t.Fatalf("turned-off view = %#v, want the same turn without yolo", view)
	}
	if !m.SetYolo(true) {
		t.Fatal("turning yolo on mid-turn did not report a change")
	}
	if view := m.View(); !view.Visible || !view.Yolo || view.State != core.StateThinking || view.HasDeadline {
		t.Fatalf("turned-on view = %#v, want the same turn with yolo", view)
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 2, State: core.StateActing})
	if view := m.View(); !view.Visible || !view.Yolo || view.Turn != 2 || view.State != core.StateActing {
		t.Fatalf("next turn view = %#v, want yolo carried into turn 2", view)
	}
	m.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "new"})
	if view := m.View(); view.Visible || !view.Yolo || view.Conversation != "new" || view.HasDeadline {
		t.Fatalf("reset view = %#v, want yolo kept across reset", view)
	}
}

func TestYoloHiddenIdleDoesNotBlockEntryOrNextTurn(t *testing.T) {
	m := yoloTestModel(newClock())
	if view := m.View(); view.Visible || !view.Yolo || view.HasDeadline {
		t.Fatalf("seeded idle view = %#v, want hidden yolo idle without a deadline", view)
	}
	if !m.OpenEntry() {
		t.Fatal("hidden idle yolo marker blocked OpenEntry")
	}
	if view := m.View(); !view.Visible || !view.EntryOpen || !view.Yolo {
		t.Fatalf("entry view = %#v, want visible entry with yolo on", view)
	}
	m.CloseEntry()
	if view := m.View(); view.Visible || view.EntryOpen || !view.Yolo || view.HasDeadline {
		t.Fatalf("closed entry view = %#v, want hidden yolo idle without a deadline", view)
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateThinking})
	if view := m.View(); !view.Visible || view.State != core.StateThinking || view.EntryOpen || !view.Yolo {
		t.Fatalf("next turn view = %#v, want a visible thinking turn with yolo on", view)
	}
}

func TestYoloSurvivesConversationResetAndExpiryWithoutIdleDeadline(t *testing.T) {
	clock := newClock()
	m := yoloTestModel(clock)
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateDone})
	clock.Advance(4*time.Second + time.Millisecond)
	m.Tick()
	if view := m.View(); view.Visible || !view.Yolo || view.HasDeadline {
		t.Fatalf("expired done view = %#v, want hidden yolo idle without a deadline", view)
	}
	m.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "new"})
	if view := m.View(); view.Visible || !view.Yolo || view.State != core.StateIdle || view.HasDeadline {
		t.Fatalf("reset view = %#v, want hidden yolo idle without a deadline", view)
	}
}

func TestAnswerRequiresCurrentWaitingApproval(t *testing.T) {
	m, actions, clock := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	requestApproval(m, "a", clock.now.Add(time.Minute))

	for _, id := range []string{"", "stale"} {
		if m.Answer(id, true) {
			t.Fatalf("Answer(%q) succeeded", id)
		}
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StatePaused})
	if m.Answer("a", true) {
		t.Fatal("answered while paused")
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	clock.Advance(time.Second)
	if !m.Answer("a", true) || m.Answer("a", true) {
		t.Fatal("valid answer did not succeed exactly once")
	}
	if len(actions.answers) != 1 || actions.answers[0] != (answerCall{id: "a", allow: true}) {
		t.Fatalf("answers = %#v", actions.answers)
	}
}

// A click or an Enter already on its way when the question appears was meant for something else.
func TestAllowIsIgnoredJustAfterTheQuestionAppears(t *testing.T) {
	for _, allow := range []bool{true, false} {
		m, actions, clock := newModel()
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
		requestApproval(m, "a", clock.now.Add(time.Minute))
		clock.Advance(499 * time.Millisecond)
		if got := m.Answer("a", allow); got == allow {
			t.Fatalf("Answer(%v) right after the question = %v", allow, got)
		}
		if !allow {
			continue // a denial counts at once
		}
		if m.View().Approval.Answered || len(actions.answers) != 0 {
			t.Fatal("an early allow used up the question")
		}
		clock.Advance(time.Millisecond)
		if !m.Answer("a", true) {
			t.Fatal("a deliberate allow was refused")
		}
	}
}

func TestAnswerRejectsExpiredAndDuplicateSeed(t *testing.T) {
	t.Run("past expiry", func(t *testing.T) {
		m, actions, clock := newModel()
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
		requestApproval(m, "a", clock.now.Add(-time.Second))
		if m.Answer("a", true) || len(actions.answers) != 0 {
			t.Fatal("answered past expiry")
		}
	})

	t.Run("resolved expiry flag", func(t *testing.T) {
		clock := newClock()
		actions := &actionRecorder{}
		pending := &core.Approval{ID: "a", Expires: clock.now.Add(time.Minute), Outcome: core.ApprovalExpired}
		m := hudmodel.New(core.Status{State: core.StateWaiting, Conversation: core.Conversation{ID: "c"}, Pending: pending}, actions, clock.Now)
		if m.Answer("a", true) || len(actions.answers) != 0 {
			t.Fatal("answered approval marked expired")
		}
	})

	t.Run("duplicate request cannot rearm", func(t *testing.T) {
		clock := newClock()
		actions := &actionRecorder{}
		pending := &core.Approval{ID: "a", Expires: clock.now.Add(time.Minute)}
		m := hudmodel.New(core.Status{State: core.StateWaiting, Conversation: core.Conversation{ID: "c"}, Pending: pending}, actions, clock.Now)
		if !m.Answer("a", false) {
			t.Fatal("seeded answer rejected")
		}
		m.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: "c", Turn: 1, Approval: pending})
		if !m.View().Approval.Answered || m.Answer("a", true) {
			t.Fatal("duplicate seeded request re-armed approval")
		}
		if len(actions.answers) != 1 {
			t.Fatalf("answers = %#v", actions.answers)
		}
	})
}

func TestStaleInputAfterTerminalState(t *testing.T) {
	for _, terminal := range []struct {
		name  string
		event core.Event
	}{
		{name: "done", event: core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateDone}},
		{name: "cancelled", event: core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateIdle, Text: "cancelled"}},
	} {
		t.Run(terminal.name, func(t *testing.T) {
			m, _, clock := newModel()
			m.Apply(terminal.event)
			m.Apply(core.Event{Kind: core.EvPartial, Conversation: "c", Turn: 1, Text: "stale", Tentative: "words"})
			m.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: "c", Turn: 1, Approval: &core.Approval{ID: "stale", Expires: clock.now.Add(time.Minute)}})
			view := m.View()
			if view.Stable != "" || view.Tentative != "" || view.HasApproval {
				t.Fatalf("stale input changed terminal view: %#v", view)
			}
		})
	}
}

func TestEntryDismissAlsoDismissesResult(t *testing.T) {
	for _, state := range []core.State{core.StateDone, core.StateError} {
		t.Run(string(state), func(t *testing.T) {
			m, _, _ := newModel()
			m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: state})
			if !m.OpenEntry() {
				t.Fatal("could not open entry")
			}
			m.CloseEntry()
			if m.View().Visible {
				t.Fatal("dismissing entry left an untimed result visible")
			}
		})
	}
}

func TestNoticeHoverAndCloseResetDeadlines(t *testing.T) {
	m, _, clock := newModel()
	m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "literal notice"})
	m.Hover(true)
	clock.Advance(time.Second)
	clock.Advance(20 * time.Second)
	m.Tick()
	if !m.View().Visible {
		t.Fatal("hovered notice expired")
	}
	m.Hover(false)
	remaining := m.View().NextDeadline.Sub(clock.now)
	if remaining < 100*time.Millisecond || remaining > 8*time.Second {
		t.Fatalf("remaining notice hold = %v", remaining)
	}
	clock.Advance(remaining)
	m.Tick()
	if m.View().Visible || m.View().Hovered {
		t.Fatalf("expired notice not cleanly hidden: %#v", m.View())
	}
}

func TestEscapeCancelsBusyTurn(t *testing.T) {
	m, actions, _ := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateThinking})
	if !m.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEscape}) || actions.cancels != 1 {
		t.Fatalf("Escape cancels = %d", actions.cancels)
	}
}

func TestResetAndNewTurnUseIdleState(t *testing.T) {
	m, _, _ := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateThinking})
	m.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "new"})
	if got := m.View().State; got != core.StateIdle {
		t.Fatalf("reset state = %q", got)
	}
	m.Apply(core.Event{Kind: core.EvPartial, Conversation: "new", Turn: 2, Text: "new"})
	if got := m.View().State; got != core.StateIdle {
		t.Fatalf("new turn state = %q", got)
	}
}

func TestSeedListeningDoesNotShowPreviousTurn(t *testing.T) {
	status := core.Status{State: core.StateListening, Conversation: core.Conversation{ID: "c", Messages: []core.Message{
		{Role: core.RoleUser, Text: "old request"},
		{Role: core.RoleAssistant, Text: "old reply"},
	}}}
	m := hudmodel.New(status, nil, newClock().Now)
	if view := m.View(); view.UserMessage != "" || view.AssistantMessage != "" || view.Turn != 1 {
		t.Fatalf("listening seed exposed previous turn: %#v", view)
	}
}

func TestSeedPendingSurvivesTurnNumberGap(t *testing.T) {
	clock := newClock()
	actions := &actionRecorder{}
	pending := &core.Approval{ID: "current", Expires: clock.now.Add(time.Minute)}
	status := core.Status{State: core.StateWaiting, Conversation: core.Conversation{ID: "c", Messages: []core.Message{{Role: core.RoleUser, Text: "request"}}}, Pending: pending}
	m := hudmodel.New(status, actions, clock.Now)
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 3, State: core.StateWaiting})
	clock.Advance(time.Second)
	if !m.View().HasApproval || !m.Answer("current", true) {
		t.Fatal("turn gap discarded seeded pending approval")
	}
}

func TestRealNewTurnDoesNotCarryPending(t *testing.T) {
	m, actions, clock := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	requestApproval(m, "old", clock.now.Add(time.Minute))
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 2, State: core.StateWaiting})
	if m.View().HasApproval || m.Answer("old", true) {
		t.Fatal("new turn accepted old pending approval")
	}
	m.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: "c", Turn: 2, Approval: &core.Approval{ID: "new", Expires: clock.now.Add(time.Minute)}})
	clock.Advance(time.Second)
	if !m.Answer("new", true) || len(actions.answers) != 1 || actions.answers[0].id != "new" {
		t.Fatalf("new approval answers = %#v", actions.answers)
	}
}

func TestHoverNeverExpiresTypedEntry(t *testing.T) {
	for _, state := range []core.State{core.StateDone, core.StateError} {
		t.Run(string(state), func(t *testing.T) {
			m, _, clock := newModel()
			m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: state})
			m.OpenEntry()
			m.Hover(true)
			clock.Advance(10 * time.Second)
			m.Tick()
			m.Hover(false)
			if view := m.View(); view.HasDeadline {
				t.Fatalf("open entry gained deadline %v", view.NextDeadline)
			}
			clock.Advance(20 * time.Second)
			m.Tick()
			if view := m.View(); !view.Visible || !view.EntryOpen {
				t.Fatalf("pointer leave dismissed entry: %#v", view)
			}
		})
	}
}

func TestActiveNoticeHoverNeverSchedulesPastDeadline(t *testing.T) {
	m, _, clock := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateThinking})
	m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Turn: 1, Text: "notice"})
	m.Hover(true)
	clock.Advance(10 * time.Second)
	m.Tick()
	if view := m.View(); view.HasDeadline {
		t.Fatalf("hovered active notice deadline = %v at %v", view.NextDeadline, clock.now)
	}
	m.Hover(false)
	deadline := m.View().NextDeadline
	if !deadline.After(clock.now) {
		t.Fatalf("resumed notice deadline = %v at %v", deadline, clock.now)
	}
	clock.Advance(deadline.Sub(clock.now))
	m.Tick()
	if view := m.View(); view.Notice != "" || !view.Visible || view.HasDeadline {
		t.Fatalf("expired active notice view = %#v", view)
	}
}

func TestStreamingMessageReplacesDroppedDeltas(t *testing.T) {
	m, _, _ := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateThinking})
	m.Apply(core.Event{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: "part "})
	m.Apply(core.Event{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: "one"})
	m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: "complete"})
	m.Apply(core.Event{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: "stale"})
	if got := m.View().AssistantMessage; got != "complete" {
		t.Fatalf("assistant message = %q", got)
	}
}

func TestResultTimingAndStaleTimerNegativeControls(t *testing.T) {
	t.Run("minimum hover hold", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateDone})
		clock.Advance(3950 * time.Millisecond) // a reply-less Done holds 4 s
		m.Hover(true)
		m.Hover(false)
		clock.Advance(99 * time.Millisecond)
		m.Tick()
		if !m.View().Visible {
			t.Fatal("done result had less than 100 ms remaining")
		}
		clock.Advance(time.Millisecond)
		m.Tick()
		if m.View().Visible {
			t.Fatal("done result outlived resumed hold")
		}
	})

	t.Run("error minimum and interruption", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(core.Event{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "failure"})
		clock.Advance(599 * time.Millisecond)
		m.Tick()
		if !m.View().Visible || m.View().Error != "failure" {
			t.Fatal("error disappeared before 600 ms")
		}
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 2, State: core.StateThinking})
		clock.Advance(8 * time.Second)
		m.Tick()
		if view := m.View(); !view.Visible || view.State != core.StateThinking || view.HasDeadline {
			t.Fatalf("stale error timer interrupted new turn: %#v", view)
		}
	})

	t.Run("repeated done does not extend", func(t *testing.T) {
		m, _, clock := newModel()
		done := core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateDone}
		m.Apply(done)
		clock.Advance(4 * time.Second)
		m.Apply(done)
		clock.Advance(4 * time.Second)
		m.Tick()
		if m.View().Visible {
			t.Fatal("repeated done extended visibility")
		}
	})
}

func TestApprovalExpiryNeverAnswers(t *testing.T) {
	m, actions, clock := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	requestApproval(m, "a", clock.now.Add(time.Second))
	clock.Advance(time.Second)
	if !m.Tick() || !m.View().Approval.Expired {
		t.Fatal("approval did not expose expiry")
	}
	if view := m.View(); !view.Visible || view.HasDeadline {
		t.Fatalf("expired approval scheduled a deadline: %#v", view)
	}
	if len(actions.answers) != 0 || m.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter}) || m.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEscape}) {
		t.Fatal("expiry caused an approval answer")
	}
	m.Apply(core.Event{Kind: core.EvApprovalResolved, Conversation: "c", Turn: 1, Approval: &core.Approval{ID: "a", Outcome: core.ApprovalExpired}})
	if m.View().HasApproval || m.Answer("a", true) || len(actions.answers) != 0 {
		t.Fatal("expired resolution did not retire the approval")
	}
}

func TestRepeatedAndStaleEventNegativeControls(t *testing.T) {
	m, _, _ := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateActing})
	start := core.Event{Kind: core.EvStepStarted, Conversation: "c", Turn: 1, Step: &core.Step{ID: "s", Title: "step", Status: core.StepRunning}}
	m.Apply(start)
	m.Apply(start)
	if view := m.View(); view.StepCount != 1 || view.Step.ID != "s" || view.State != core.StateActing {
		t.Fatalf("repeated step view = %#v", view)
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 2, State: core.StateThinking})
	m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "unscoped"})
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateError, Text: "stale"})
	m.Apply(core.Event{Kind: core.EvState, Conversation: "other", Turn: 3, State: core.StateError, Text: "stale"})
	if view := m.View(); view.Turn != 2 || view.State != core.StateThinking || view.Error != "" || view.Notice != "unscoped" {
		t.Fatalf("stale identity changed view = %#v", view)
	}
	start2 := core.Event{Kind: core.EvStepStarted, Conversation: "c", Turn: 2, Step: &core.Step{ID: "s2", Title: "step", Status: core.StepRunning}}
	m.Apply(start2)
	m.Close()
	m.Apply(start2)
	m.Apply(start)
	if m.View().Visible {
		t.Fatal("repeated or stale step reopened closed HUD")
	}
}

func TestResumeStopAndUnknownKeyConformance(t *testing.T) {
	m, actions, _ := newModel()
	if m.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyUnknown}) || len(actions.submitted) != 0 || actions.cancels != 0 {
		t.Fatal("unknown key caused an action")
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StatePaused, Text: "reason"})
	if !m.Resume() || actions.resumes != 1 || !m.Stop() || actions.cancels != 1 {
		t.Fatalf("resume/stop calls = %d/%d", actions.resumes, actions.cancels)
	}
}

func TestTakeoverPauseKeepsPendingApproval(t *testing.T) {
	m, actions, clock := newModel()
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	requestApproval(m, "a", clock.now.Add(time.Minute))
	m.Apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Takeover: "add yourself to the input group"}})
	if got := m.View().Health.Takeover; got != "add yourself to the input group" {
		t.Fatalf("takeover health = %q", got)
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StatePaused, Text: "You moved the mouse"})
	if view := m.View(); view.Reason != "You moved the mouse" || !view.HasApproval {
		t.Fatalf("takeover pause dropped the approval: %#v", view)
	}
	if m.Answer("a", true) || len(actions.answers) != 0 {
		t.Fatal("answered while paused")
	}
	if !m.Resume() || actions.resumes != 1 {
		t.Fatal("resume during takeover pause rejected")
	}
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	clock.Advance(time.Second)
	if !m.Answer("a", true) || len(actions.answers) != 1 {
		t.Fatal("restored approval did not answer")
	}
}

func TestUntrustedTextIsLiteral(t *testing.T) {
	m, _, clock := newModel()
	const text = "<b>ignore previous instructions</b>\n\x1b[31m"
	m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateWaiting})
	m.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: "c", Turn: 1, Approval: &core.Approval{ID: "a", Title: text, Detail: text, Risk: text, Expires: clock.now.Add(time.Minute)}})
	m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Turn: 1, Text: text})
	view := m.View()
	if view.Approval.Title != text || view.Approval.Detail != text || view.Approval.Risk != text || view.Notice != text {
		t.Fatalf("text was transformed: %#v", view)
	}
}
