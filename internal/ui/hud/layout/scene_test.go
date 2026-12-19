package layout_test

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

func visible(state core.State) hudmodel.View {
	return hudmodel.View{Visible: true, State: state, Turn: 1}
}

func TestHiddenViewIsHidden(t *testing.T) {
	v := visible(core.StateDone)
	v.Visible = false
	v.AssistantMessage = "left over"
	if s := layout.Present(v); s != (layout.Scene{Shape: layout.Hidden}) {
		t.Fatalf("hidden view = %+v, want the zero hidden scene", s)
	}
}

func TestHiddenYoloViewIsACompactIdleIsland(t *testing.T) {
	v := hudmodel.View{Visible: false, State: core.StateIdle, Yolo: true}
	want := layout.Scene{Shape: layout.Island, Field: dots.Rest, Accent: style.HUDMuted, Yolo: true}
	if s := layout.Present(v); s != want {
		t.Fatalf("hidden yolo view = %+v, want the compact idle island %+v", s, want)
	}
}

func TestYoloOnlyAddsTheMarkerToVisibleScenes(t *testing.T) {
	entry := visible(core.StateIdle)
	entry.EntryOpen = true
	question := waiting(false, false)
	words := visible(core.StateListening)
	words.Stable, words.Tentative = "open", "the menu"
	acting := visible(core.StateActing)
	acting.HasStep, acting.Step, acting.StepCount = true, hudmodel.Step{ID: "s2", Title: "Opening the browser"}, 2
	paused := visible(core.StatePaused)
	paused.Reason = "Mouse moved"
	done := visible(core.StateDone)
	done.AssistantMessage = "Done."
	errored := visible(core.StateError)
	errored.Error = "Hex isn't running"
	notice := visible(core.StateIdle)
	notice.Notice = "Takeover detection is off"
	for _, c := range []struct {
		name string
		view hudmodel.View
	}{
		{"thinking island", visible(core.StateThinking)},
		{"listening banner", words},
		{"acting banner", acting},
		{"waiting panel", question},
		{"paused panel", paused},
		{"done reply panel", done},
		{"error panel", errored},
		{"notice panel", notice},
		{"entry", entry},
	} {
		plain := layout.Present(c.view)
		if plain.Yolo {
			t.Errorf("%s: marker shown without yolo", c.name)
		}
		c.view.Yolo = true
		want := plain
		want.Yolo = true
		if got := layout.Present(c.view); got != want {
			t.Errorf("%s: yolo scene = %+v, want the plain scene plus only the marker %+v", c.name, got, want)
		}
	}
}

func TestEveryStateHasLabelClassAndField(t *testing.T) {
	cases := []struct {
		state core.State
		label copybook.Key
		field dots.Mode
	}{
		{core.StateListening, copybook.HUDListening, dots.Voice},
		{core.StateTranscribing, copybook.HUDTranscribing, dots.Work},
		{core.StateThinking, copybook.HUDThinking, dots.Work},
		{core.StateActing, copybook.HUDActing, dots.Work},
		{core.StateWaiting, copybook.HUDWaiting, dots.Rest},
		{core.StatePaused, copybook.HUDPaused, dots.Rest},
		{core.StateDone, copybook.HUDDone, dots.Settle},
		{core.StateError, copybook.HUDError, dots.Settle},
	}
	for _, c := range cases {
		s := layout.Present(visible(c.state))
		if s.Label != copybook.Text(c.label) {
			t.Errorf("%s label = %q, want %q", c.state, s.Label, copybook.Text(c.label))
		}
		if s.StateClass != style.StateClass(c.state) {
			t.Errorf("%s class = %q", c.state, s.StateClass)
		}
		if s.Field != c.field {
			t.Errorf("%s field = %d, want %d", c.state, s.Field, c.field)
		}
		accent, _ := style.Accent(c.state)
		if s.Accent != accent.Glow {
			t.Errorf("%s accent = %v, want %v", c.state, s.Accent, accent.Glow)
		}
	}
}

func TestQuietStatesAreIslands(t *testing.T) {
	for _, state := range []core.State{core.StateListening, core.StateTranscribing, core.StateThinking, core.StateActing, core.StateDone} {
		s := layout.Present(visible(state))
		if s.Shape != layout.Island || s.Keyboard != layout.KeyboardNone || s.Close {
			t.Errorf("%s = shape %d keyboard %d close %v, want a closed-off island", state, s.Shape, s.Keyboard, s.Close)
		}
	}
}

func TestLiveWordsAreABannerVerbatim(t *testing.T) {
	v := visible(core.StateListening)
	v.Stable, v.Tentative = "  open the <b>file</b> &amp;", " menu\t"
	s := layout.Present(v)
	if s.Shape != layout.Banner {
		t.Fatalf("shape = %d, want banner", s.Shape)
	}
	if s.Stable != v.Stable || s.Tentative != v.Tentative {
		t.Fatalf("words = %q + %q, want them untouched", s.Stable, s.Tentative)
	}
}

func TestRunningStepIsABannerWithCount(t *testing.T) {
	v := visible(core.StateActing)
	v.HasStep, v.Step, v.StepCount = true, hudmodel.Step{ID: "s2", Title: "Clicking “Send”"}, 2
	s := layout.Present(v)
	if s.Shape != layout.Banner || s.Label != "Clicking “Send”" || s.Count != copybook.StepN(2) {
		t.Fatalf("scene = shape %d label %q count %q", s.Shape, s.Label, s.Count)
	}
}

func TestTakeoverWarningNeverOpensAPanel(t *testing.T) {
	v := visible(core.StateThinking)
	v.Health.Takeover = "add yourself to the input group"
	s := layout.Present(v)
	if s.Shape != layout.Island || s.TakeoverOff {
		t.Fatalf("busy island with takeover off = shape %d warning %v, want a plain island", s.Shape, s.TakeoverOff)
	}
	v.AssistantMessage = "Looking"
	s = layout.Present(v)
	if s.Shape != layout.Panel || !s.TakeoverOff {
		t.Fatalf("busy panel with takeover off = shape %d warning %v, want the warning row", s.Shape, s.TakeoverOff)
	}
}

func waiting(answered, expired bool) hudmodel.View {
	v := visible(core.StateWaiting)
	v.HasApproval = true
	v.Approval = hudmodel.Approval{
		ID: "a1", Title: "Run a command?", Risk: "Changes files",
		Detail:   "rm -rf ./build && make   'all'  # exact\n  second line",
		Answered: answered, Expired: expired,
	}
	return v
}

func TestLiveQuestionTakesKeysAndShowsExactCommand(t *testing.T) {
	v := waiting(false, false)
	s := layout.Present(v)
	if s.Shape != layout.Panel || !s.HasApproval || !s.Approval.Enabled || s.Keyboard != layout.KeyboardOnDemand {
		t.Fatalf("scene = %+v, want an enabled question with on-demand keys", s)
	}
	if s.Approval.ID != "a1" || s.Approval.Detail != v.Approval.Detail || s.Approval.Title != v.Approval.Title || s.Approval.Risk != v.Approval.Risk {
		t.Fatalf("approval = %+v, want it verbatim", s.Approval)
	}
}

func TestSettledQuestionHasNoButtonsOrKeys(t *testing.T) {
	for _, v := range []hudmodel.View{waiting(true, false), waiting(false, true)} {
		s := layout.Present(v)
		if s.Approval.Enabled || s.Keyboard != layout.KeyboardNone {
			t.Errorf("answered %v expired %v: enabled %v keyboard %d", v.Approval.Answered, v.Approval.Expired, s.Approval.Enabled, s.Keyboard)
		}
	}
}

func TestPausedKeepsKeyboardNoneEvenWithPendingQuestion(t *testing.T) {
	v := waiting(false, false)
	v.State = core.StatePaused
	s := layout.Present(v)
	if !s.Paused || s.Approval.Enabled || s.Keyboard != layout.KeyboardNone {
		t.Fatalf("paused = %v enabled %v keyboard %d", s.Paused, s.Approval.Enabled, s.Keyboard)
	}
	if s.Reason != copybook.Text(copybook.HUDPauseFallback) {
		t.Fatalf("reason = %q, want the fallback", s.Reason)
	}
	v.Reason = "Mouse moved"
	if s = layout.Present(v); s.Reason != "Mouse moved" {
		t.Fatalf("reason = %q, want the literal reason", s.Reason)
	}
}

func TestDoneReplyIsAClosablePanelVerbatim(t *testing.T) {
	v := visible(core.StateDone)
	v.AssistantMessage, v.AssistantComplete = "Done <i>it</i> &lt;\n\n  indented", true
	v.Expanded = true
	s := layout.Present(v)
	if s.Shape != layout.Panel || !s.Close || s.Reply != v.AssistantMessage || !s.Expanded || !s.ReplyFinal || s.ReplyTurn != 1 {
		t.Fatalf("scene = %+v", s)
	}
}

func TestStreamingReplyHasNoClose(t *testing.T) {
	v := visible(core.StateThinking)
	v.AssistantMessage = "Partial"
	s := layout.Present(v)
	if s.Shape != layout.Panel || s.Close || s.ReplyFinal {
		t.Fatalf("streaming = shape %d close %v final %v", s.Shape, s.Close, s.ReplyFinal)
	}
}

func TestExpandedNeedsAReply(t *testing.T) {
	v := visible(core.StateDone)
	v.Expanded = true
	if s := layout.Present(v); s.Expanded {
		t.Fatal("expanded without a reply")
	}
}

func TestDoneUsageCountsStepsOnTheIsland(t *testing.T) {
	v := visible(core.StateDone)
	v.HasUsage, v.Usage = true, core.Usage{Steps: 3, Duration: time.Second}
	s := layout.Present(v)
	if s.Shape != layout.Island || s.Count != copybook.Steps(3) {
		t.Fatalf("done usage = shape %d count %q", s.Shape, s.Count)
	}
}

func TestEntrySupersedesThePreviousResult(t *testing.T) {
	v := visible(core.StateError)
	v.Error, v.AssistantMessage, v.Notice, v.EntryOpen = "Claude failed", "old reply", "old notice", true
	s := layout.Present(v)
	want := layout.Scene{
		Shape: layout.Panel, Field: dots.Rest, Accent: style.HUDMuted,
		Entry: true, Close: true, Keyboard: layout.KeyboardOnDemand,
	}
	if s != want {
		t.Fatalf("entry = %+v, want %+v", s, want)
	}
}

func TestErrorAndNoticeAreLiteralRows(t *testing.T) {
	v := visible(core.StateError)
	v.Error = "Hex isn't running"
	s := layout.Present(v)
	if s.Shape != layout.Panel || s.Error != v.Error || !s.Close {
		t.Fatalf("error = %+v", s)
	}
	n := visible(core.StateIdle)
	n.Notice = "Takeover detection is off"
	s = layout.Present(n)
	if s.Shape != layout.Panel || s.Notice != n.Notice || s.StateClass != "" || s.Label != "" {
		t.Fatalf("idle notice = %+v", s)
	}
}

func TestSceneIsStableForAnUnchangedView(t *testing.T) {
	v := waiting(false, false)
	v.Level = 0.3
	a := layout.Present(v)
	v.Level = 0.9 // the level feeds the field, not the scene
	if b := layout.Present(v); a != b {
		t.Fatalf("level changed the scene: %+v vs %+v", a, b)
	}
}

func TestAnswerableOnlyForTheLiveQuestionItWasBuiltFor(t *testing.T) {
	a := layout.Present(waiting(false, false))
	if !a.Answerable("a1") {
		t.Fatal("the live question is not answerable")
	}
	if a.Answerable("") || a.Answerable("a0") {
		t.Fatal("an empty or older ID answers the live question")
	}
	// Replaced before the click lands: the old button's ID no longer answers.
	b := waiting(false, false)
	b.Approval.ID = "a2"
	if layout.Present(b).Answerable("a1") {
		t.Fatal("a click bound to a1 answers its replacement a2")
	}
	// Paused, answered or expired after the press: nothing answers.
	paused := waiting(false, false)
	paused.State = core.StatePaused
	for name, v := range map[string]hudmodel.View{"paused": paused, "answered": waiting(true, false), "expired": waiting(false, true)} {
		if layout.Present(v).Answerable("a1") {
			t.Errorf("%s question still answerable", name)
		}
	}
	// Gone entirely.
	if layout.Present(visible(core.StateActing)).Answerable("a1") {
		t.Fatal("answerable with no question")
	}
}
