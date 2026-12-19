package hudmodel_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// Reading time for a finished reply: 4 s plus 250 ms per word, at most 20 s.
// Longer than 64 words stays until dismissed. Errors keep the flat 8 s hold.

func words(n int) string {
	return strings.TrimSpace(strings.Repeat("word ", n))
}

func dwellFor(n int) time.Duration {
	return 4*time.Second + time.Duration(n)*250*time.Millisecond
}

func state(turn int, s core.State) core.Event {
	return core.Event{Kind: core.EvState, Conversation: "c", Turn: turn, State: s}
}

// finishTurn publishes the real success grammar: final message, then turn
// usage, then StateDone.
func finishTurn(m *hudmodel.Model, turn int, reply string) {
	m.Apply(state(turn, core.StateThinking))
	m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: turn, Text: reply})
	m.Apply(core.Event{Kind: core.EvTurnDone, Conversation: "c", Turn: turn, Usage: &core.Usage{Steps: 1}})
	m.Apply(state(turn, core.StateDone))
}

// expectDwell asserts the result is visible until exactly d after start and
// hidden at that instant.
func expectDwell(t *testing.T, m *hudmodel.Model, clock *testClock, start time.Time, d time.Duration) {
	t.Helper()
	view := m.View()
	if !view.HasDeadline || !view.NextDeadline.Equal(start.Add(d)) {
		t.Fatalf("deadline = %v (has %v), want %v after start", view.NextDeadline.Sub(start), view.HasDeadline, d)
	}
	clock.now = start.Add(d - time.Nanosecond)
	m.Tick()
	if !m.View().Visible {
		t.Fatalf("hidden %v early", time.Nanosecond)
	}
	clock.now = start.Add(d)
	m.Tick()
	if m.View().Visible {
		t.Fatal("still visible at the deadline")
	}
}

func expectUntimed(t *testing.T, m *hudmodel.Model, clock *testClock) {
	t.Helper()
	if m.View().HasDeadline {
		t.Fatalf("untimed result has a deadline: %#v", m.View())
	}
	clock.Advance(time.Hour)
	m.Tick()
	if !m.View().Visible {
		t.Fatal("untimed result hid by itself")
	}
}

func TestDwellScalesWithWordCount(t *testing.T) {
	for _, n := range []int{0, 1, 10, 40, 63, 64} {
		want := dwellFor(n)
		if want > 20*time.Second {
			want = 20 * time.Second
		}
		t.Run(strconv.Itoa(n)+" words", func(t *testing.T) {
			m, _, clock := newModel()
			start := clock.now
			finishTurn(m, 1, words(n))
			expectDwell(t, m, clock, start, want)
		})
	}
}

func TestDwellCapsAtTwentySecondsAndLongRepliesStay(t *testing.T) {
	t.Run("64 words reaches the cap exactly", func(t *testing.T) {
		m, _, clock := newModel()
		start := clock.now
		finishTurn(m, 1, words(64))
		expectDwell(t, m, clock, start, 20*time.Second)
	})
	t.Run("65 words stays until dismissed", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(65))
		expectUntimed(t, m, clock)
		m.Close()
		if m.View().Visible {
			t.Fatal("Close did not dismiss the long reply")
		}
	})
	t.Run("whitespace and newlines count as word breaks", func(t *testing.T) {
		m, _, clock := newModel()
		start := clock.now
		finishTurn(m, 1, "  one\ntwo\t three  \n\n")
		expectDwell(t, m, clock, start, dwellFor(3))
	})
}

func TestDwellUsesFinalMessageElseStreamedText(t *testing.T) {
	delta := func(text string) core.Event {
		return core.Event{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: text}
	}
	t.Run("streamed only", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		for range 10 {
			m.Apply(delta("word "))
		}
		m.Apply(state(1, core.StateDone))
		expectDwell(t, m, clock, clock.now, dwellFor(10))
	})
	t.Run("final replaces deltas", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Apply(delta("two words"))
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: words(20)})
		m.Apply(state(1, core.StateDone))
		expectDwell(t, m, clock, clock.now, dwellFor(20))
	})
}

func TestDwellOfSeededDoneStatus(t *testing.T) {
	seeded := func(reply string) (*hudmodel.Model, *testClock) {
		clock := newClock()
		status := core.Status{State: core.StateDone, Conversation: core.Conversation{ID: "c", Messages: []core.Message{
			{Role: core.RoleUser, Text: "hello"},
			{Role: core.RoleAssistant, Text: reply},
		}}}
		return hudmodel.New(status, &actionRecorder{}, clock.Now), clock
	}
	t.Run("short", func(t *testing.T) {
		m, clock := seeded(words(10))
		expectDwell(t, m, clock, clock.now, dwellFor(10))
	})
	t.Run("long", func(t *testing.T) {
		m, clock := seeded(words(65))
		if !m.View().Visible {
			t.Fatal("seeded long reply not visible")
		}
		expectUntimed(t, m, clock)
	})
	t.Run("error keeps the flat hold", func(t *testing.T) {
		clock := newClock()
		status := core.Status{State: core.StateError, Conversation: core.Conversation{ID: "c", Messages: []core.Message{
			{Role: core.RoleUser, Text: "hello"},
			{Role: core.RoleAssistant, Text: words(10)},
		}}}
		m := hudmodel.New(status, &actionRecorder{}, clock.Now)
		expectDwell(t, m, clock, clock.now, 8*time.Second)
	})
}

func TestErrorKeepsFlatHoldRegardlessOfReply(t *testing.T) {
	m, _, clock := newModel()
	start := clock.now
	m.Apply(state(1, core.StateThinking))
	m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: words(65)})
	m.Apply(core.Event{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "failure"})
	expectDwell(t, m, clock, start, 8*time.Second)
}

func TestHoverFreezesRemainingDwell(t *testing.T) {
	t.Run("mid-dwell", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(10)) // 6.5 s
		clock.Advance(2 * time.Second)
		m.Hover(true)
		if m.View().HasDeadline {
			t.Fatal("hover left a deadline armed")
		}
		clock.Advance(time.Minute)
		m.Tick()
		if !m.View().Visible {
			t.Fatal("hovered result expired")
		}
		m.Hover(false)
		resume := clock.now
		expectDwell(t, m, clock, resume, 4500*time.Millisecond)
	})
	t.Run("hovered before the turn finishes", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Hover(true)
		finishTurn(m, 1, words(10))
		clock.Advance(time.Minute)
		m.Tick()
		if !m.View().Visible || m.View().HasDeadline {
			t.Fatalf("hovered Done armed a timer: %#v", m.View())
		}
		m.Hover(false)
		expectDwell(t, m, clock, clock.now, dwellFor(10))
	})
	t.Run("long reply stays untimed after hover", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(65))
		m.Hover(true)
		m.Hover(false)
		expectUntimed(t, m, clock)
	})
	t.Run("unhover keeps the 100 ms floor", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(10))
		clock.Advance(dwellFor(10) - 10*time.Millisecond)
		m.Hover(true)
		m.Hover(false)
		expectDwell(t, m, clock, clock.now, 100*time.Millisecond)
	})
}

func TestStaleEventsAfterDoneNeverChangeDwellOrReappear(t *testing.T) {
	late := []core.Event{
		{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: "late"},
		{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: words(65)},
		{Kind: core.EvStepStarted, Conversation: "c", Turn: 1, Step: &core.Step{ID: "late", Title: "late"}},
		{Kind: core.EvStepFinished, Conversation: "c", Turn: 1, Step: &core.Step{ID: "late", Title: "late", Status: core.StepOK}},
		{Kind: core.EvPartial, Conversation: "c", Turn: 1, Text: "late"},
		state(1, core.StateDone), // repeated Done must not extend
	}
	t.Run("while the result is showing", func(t *testing.T) {
		m, _, clock := newModel()
		start := clock.now
		finishTurn(m, 1, words(10))
		clock.Advance(time.Second)
		for _, ev := range late {
			m.Apply(ev)
		}
		view := m.View()
		if view.AssistantMessage != words(10) || view.HasStep {
			t.Fatalf("late event changed the finished result: %#v", view)
		}
		expectDwell(t, m, clock, start, dwellFor(10))
	})
	t.Run("after the result hid", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(1))
		clock.Advance(time.Minute)
		m.Tick()
		for _, ev := range late {
			m.Apply(ev)
			if m.View().Visible {
				t.Fatalf("%v brought a dismissed result back", ev.Kind)
			}
		}
		if m.View().HasDeadline {
			t.Fatal("hidden model has a deadline")
		}
	})
	t.Run("a newer turn is not stale", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(1))
		clock.Advance(time.Minute)
		m.Tick()
		m.Apply(core.Event{Kind: core.EvStepStarted, Conversation: "c", Turn: 2, Step: &core.Step{ID: "s", Title: "step"}})
		if view := m.View(); !view.Visible || !view.HasStep || view.HasDeadline {
			t.Fatalf("new turn's first step was dropped: %#v", view)
		}
	})
}

func TestCancelAndResetCancelPendingDwell(t *testing.T) {
	t.Run("cancel after a streamed reply", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Apply(core.Event{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: words(10)})
		m.Apply(core.Event{Kind: core.EvTurnDone, Conversation: "c", Turn: 1, Usage: &core.Usage{Cancelled: true}})
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateIdle, Text: "cancelled"})
		if view := m.View(); view.Visible || view.HasDeadline {
			t.Fatalf("cancel left the HUD up: %#v", view)
		}
		m.Apply(core.Event{Kind: core.EvStepFinished, Conversation: "c", Turn: 1, Step: &core.Step{ID: "x", Status: core.StepOK}})
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: "late"})
		clock.Advance(time.Minute)
		m.Tick()
		if m.View().Visible {
			t.Fatal("late events after cancel resurrected the HUD")
		}
	})
	t.Run("cancel during a done result drops its dwell", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(10))
		m.Hover(true)
		m.Apply(state(1, core.StateIdle))
		if view := m.View(); view.Visible || view.Hovered || view.HasDeadline {
			t.Fatalf("idle left hover or deadline behind: %#v", view)
		}
		clock.Advance(time.Minute)
		m.Tick()
		m.Hover(false)
		if m.View().HasDeadline || m.View().Visible {
			t.Fatalf("stale hover resumed a dwell: %#v", m.View())
		}
	})
	t.Run("reset drops dwell and ignores the old conversation", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(10))
		m.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "d"})
		if view := m.View(); view.Visible || view.HasDeadline || view.State != core.StateIdle || view.AssistantMessage != "" {
			t.Fatalf("reset kept the finished result: %#v", view)
		}
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateDone})
		if m.View().Visible {
			t.Fatal("old conversation's Done showed after reset")
		}
		start := clock.now
		m.Apply(core.Event{Kind: core.EvState, Conversation: "d", Turn: 1, State: core.StateDone})
		expectDwell(t, m, clock, start, dwellFor(0))
	})
	t.Run("new turn replaces a running dwell", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(10))
		clock.Advance(time.Second)
		m.Apply(state(2, core.StateListening))
		if view := m.View(); !view.Visible || view.HasDeadline || view.AssistantMessage != "" {
			t.Fatalf("new turn carried the old result: %#v", view)
		}
		clock.Advance(time.Minute)
		m.Tick()
		if !m.View().Visible {
			t.Fatal("old dwell hid the new turn")
		}
	})
}

// The orchestrator emits a non-cancelled EvTurnDone only on success, after the
// final text was flushed, immediately before StateDone. A view sampled between
// the two events must already read as finished.
func successDone(turn int) core.Event {
	return core.Event{Kind: core.EvTurnDone, Conversation: "c", Turn: turn, Usage: &core.Usage{Steps: 2, Model: "m"}}
}

func TestSuccessfulTurnDonePromotesToDoneWhenFinalMessageIsAvailable(t *testing.T) {
	for _, from := range []core.State{core.StateThinking, core.StateActing, core.StateWaiting} {
		t.Run(string(from), func(t *testing.T) {
			m, _, clock := newModel()
			start := clock.now
			m.Apply(state(1, from))
			m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: words(10)})
			m.Apply(successDone(1))
			view := m.View()
			if view.State != core.StateDone || !view.Visible || !view.HasUsage || view.Usage.Steps != 2 || view.HasApproval {
				t.Fatalf("view after TurnDone alone = %#v", view)
			}
			expectDwell(t, m, clock, start, dwellFor(10))
		})
	}
}

// promoted runs the success grammar up to, but not including, StateDone.
func promoted(reply string) (*hudmodel.Model, *testClock) {
	m, _, clock := newModel()
	m.Apply(state(1, core.StateThinking))
	m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: reply})
	m.Apply(successDone(1))
	return m, clock
}

func TestPromotionThenDuplicateDoneAndUserActions(t *testing.T) {
	late := func(m *hudmodel.Model) {
		m.Apply(state(1, core.StateDone))
		m.Apply(successDone(1))
		m.Apply(core.Event{Kind: core.EvUserMessage, Conversation: "c", Turn: 1, Text: "late"})
	}
	t.Run("duplicates do not extend", func(t *testing.T) {
		m, clock := promoted(words(10))
		start := clock.now
		clock.Advance(3 * time.Second)
		late(m)
		expectDwell(t, m, clock, start, dwellFor(10))
	})
	t.Run("long reply is untimed", func(t *testing.T) {
		m, clock := promoted(words(65))
		late(m)
		expectUntimed(t, m, clock)
	})
	t.Run("hover freezes the promoted dwell", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Hover(true)
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: words(10)})
		m.Apply(successDone(1))
		clock.Advance(time.Minute)
		m.Tick()
		if view := m.View(); view.State != core.StateDone || !view.Visible || view.HasDeadline {
			t.Fatalf("hovered promotion = %#v", view)
		}
		m.Hover(false)
		expectDwell(t, m, clock, clock.now, dwellFor(10))
	})
	t.Run("an entry opened right after success survives", func(t *testing.T) {
		m, clock := promoted(words(10))
		if !m.OpenEntry() {
			t.Fatal("entry refused after success")
		}
		late(m)
		clock.Advance(time.Hour)
		m.Tick()
		if view := m.View(); !view.Visible || !view.EntryOpen || view.HasDeadline || view.UserMessage != "" {
			t.Fatalf("duplicate events clobbered the typed entry: %#v", view)
		}
	})
	t.Run("manual dismissal wins", func(t *testing.T) {
		m, _ := promoted(words(10))
		m.Close()
		late(m)
		if view := m.View(); view.Visible || view.HasDeadline {
			t.Fatalf("duplicates revived a dismissed result: %#v", view)
		}
	})
}

func TestNoticesAndErrorsNeverClobberEntryOrRestartHiddenTimers(t *testing.T) {
	t.Run("notice over a typed entry", func(t *testing.T) {
		m, _, clock := newModel()
		m.OpenEntry()
		m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "heads up"})
		clock.Advance(8 * time.Second)
		m.Tick()
		if view := m.View(); !view.Visible || !view.EntryOpen || view.Notice != "" || view.HasDeadline {
			t.Fatalf("notice expiry hid or outlived the entry: %#v", view)
		}
	})
	t.Run("hovered notice over a typed entry resumes and expires", func(t *testing.T) {
		m, _, clock := newModel()
		m.OpenEntry()
		m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "heads up"})
		m.Hover(true)
		clock.Advance(time.Minute)
		m.Hover(false)
		clock.Advance(8 * time.Second)
		m.Tick()
		if view := m.View(); !view.EntryOpen || view.Notice != "" || view.HasDeadline {
			t.Fatalf("view = %#v", view)
		}
	})
	t.Run("opening the entry drops a stale notice", func(t *testing.T) {
		m, _, _ := newModel()
		m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "old"})
		m.OpenEntry()
		if view := m.View(); view.Notice != "" || view.HasDeadline {
			t.Fatalf("view = %#v", view)
		}
	})
	t.Run("notice reviving a dismissed result expires with its own hold", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(1))
		clock.Advance(time.Minute)
		m.Tick()
		m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "later"})
		view := m.View()
		if view.AssistantMessage != "" || view.UserMessage != "" || view.Notice != "later" || view.State != core.StateDone || view.Turn != 1 || !view.HasUsage {
			t.Fatalf("notice redrew the dismissed reply or lost its identity: %#v", view)
		}
		expectDwell(t, m, clock, clock.now, 8*time.Second)
	})
	t.Run("notice after a dismissed error hides the error text", func(t *testing.T) {
		m, _, clock := newModel()
		errEv := core.Event{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "failure"}
		m.Apply(errEv)
		clock.Advance(8 * time.Second)
		m.Tick()
		m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "later"})
		if view := m.View(); view.Error != "" || view.State != core.StateError || view.Notice != "later" || !view.Visible {
			t.Fatalf("view = %#v", view)
		}
		clock.Advance(8 * time.Second)
		m.Tick()
		m.Apply(errEv) // a duplicate of the dismissed error must still be ignored
		if view := m.View(); view.Visible || view.Error != "" {
			t.Fatalf("duplicate error revived after the notice: %#v", view)
		}
	})
	t.Run("notice over a long untimed reply leaves it untimed", func(t *testing.T) {
		m, _, clock := newModel()
		finishTurn(m, 1, words(65))
		m.Apply(core.Event{Kind: core.EvNotice, Conversation: "c", Text: "fyi"})
		clock.Advance(8 * time.Second)
		m.Tick()
		m.Hover(true)
		m.Hover(false)
		if view := m.View(); view.Notice != "" || !view.Visible {
			t.Fatalf("view = %#v", view)
		}
		expectUntimed(t, m, clock)
	})
	t.Run("repeated error after hide stays hidden", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(core.Event{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "failure"})
		clock.Advance(8 * time.Second)
		m.Tick()
		m.Apply(core.Event{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "failure"})
		if view := m.View(); view.Visible || view.HasDeadline {
			t.Fatalf("repeated error restarted the hold: %#v", view)
		}
	})
}

func TestLateUserMessageAfterTerminalKeepsDwell(t *testing.T) {
	m, _, clock := newModel()
	start := clock.now
	m.Apply(state(1, core.StateThinking))
	m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: words(5)})
	m.Apply(state(1, core.StateDone))
	m.Apply(core.Event{Kind: core.EvUserMessage, Conversation: "c", Turn: 1, Text: "late"})
	if m.View().UserMessage != "" {
		t.Fatal("late user message accepted after Done")
	}
	expectDwell(t, m, clock, start, dwellFor(5))
}

func TestTurnDoneWithoutCompletedFinalMessageDoesNotPromote(t *testing.T) {
	t.Run("only streamed deltas", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Apply(core.Event{Kind: core.EvAssistantDelta, Conversation: "c", Turn: 1, Text: "partial"})
		m.Apply(successDone(1))
		clock.Advance(time.Minute)
		m.Tick()
		if view := m.View(); view.State != core.StateThinking || !view.Visible || view.HasDeadline || !view.HasUsage {
			t.Fatalf("view = %#v", view)
		}
		m.Apply(state(1, core.StateDone))
		expectDwell(t, m, clock, clock.now, dwellFor(1))
	})
	t.Run("no usage", func(t *testing.T) {
		m, _, _ := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: "hi"})
		m.Apply(core.Event{Kind: core.EvTurnDone, Conversation: "c", Turn: 1})
		if view := m.View(); view.State != core.StateThinking || view.HasDeadline || view.HasUsage {
			t.Fatalf("unknown usage promoted: %#v", view)
		}
	})
}

func TestCancelledOrFailedTurnDoneNeverPromotes(t *testing.T) {
	t.Run("cancelled usage keeps the running state until Idle", func(t *testing.T) {
		m, _, _ := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: "hi"})
		m.Apply(core.Event{Kind: core.EvTurnDone, Conversation: "c", Turn: 1, Usage: &core.Usage{Cancelled: true}})
		if view := m.View(); view.State != core.StateThinking || view.HasDeadline {
			t.Fatalf("cancelled TurnDone promoted: %#v", view)
		}
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateIdle, Text: "cancelled"})
		if view := m.View(); view.State != core.StateIdle || view.Visible || view.HasDeadline {
			t.Fatalf("cancel did not win: %#v", view)
		}
	})
	t.Run("error stays error", func(t *testing.T) {
		m, _, clock := newModel()
		start := clock.now
		m.Apply(state(1, core.StateThinking))
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: "hi"})
		m.Apply(core.Event{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "failure"})
		clock.Advance(time.Second)
		m.Apply(successDone(1))
		if view := m.View(); view.State != core.StateError || view.Error != "failure" {
			t.Fatalf("TurnDone overrode the error: %#v", view)
		}
		expectDwell(t, m, clock, start, 8*time.Second)
	})
	t.Run("cancelled turn does not resurrect on a late success event", func(t *testing.T) {
		m, _, clock := newModel()
		m.Apply(state(1, core.StateThinking))
		m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 1, Text: "hi"})
		m.Apply(core.Event{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateIdle, Text: "cancelled"})
		m.Apply(successDone(1))
		clock.Advance(time.Minute)
		m.Tick()
		if view := m.View(); view.State != core.StateIdle || view.Visible || view.HasDeadline {
			t.Fatalf("late TurnDone resurrected a cancelled turn: %#v", view)
		}
	})
}

func TestSuccessfulTurnDoneNeverRevivesHiddenResult(t *testing.T) {
	m, _, clock := newModel()
	finishTurn(m, 1, words(1))
	clock.Advance(time.Minute)
	m.Tick()
	if m.View().Visible {
		t.Fatal("setup: result still visible")
	}
	m.Apply(successDone(1))
	if view := m.View(); view.Visible || view.HasDeadline || view.State != core.StateDone {
		t.Fatalf("late TurnDone revived a hidden result: %#v", view)
	}
}

func TestOlderTerminalEventsAfterNewTurnAreIgnored(t *testing.T) {
	m, _, clock := newModel()
	finishTurn(m, 1, words(10))
	m.Apply(state(2, core.StateThinking))
	m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "c", Turn: 2, Text: "second"})
	for _, ev := range []core.Event{
		state(1, core.StateDone),
		successDone(1),
		{Kind: core.EvError, Conversation: "c", Turn: 1, Text: "old failure"},
		{Kind: core.EvState, Conversation: "c", Turn: 1, State: core.StateIdle, Text: "cancelled"},
	} {
		m.Apply(ev)
	}
	clock.Advance(time.Minute)
	m.Tick()
	view := m.View()
	if view.State != core.StateThinking || !view.Visible || view.HasDeadline || view.Turn != 2 || view.Error != "" || view.AssistantMessage != "second" {
		t.Fatalf("older terminal event leaked into turn 2: %#v", view)
	}
	m.Apply(successDone(2))
	if m.View().State != core.StateDone {
		t.Fatalf("turn 2 did not finish: %#v", m.View())
	}
}
