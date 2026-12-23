package layout_test

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// GDK keyvals (X keysyms).
const (
	kReturn   = 0xff0d
	kKPEnter  = 0xff8d
	kISOEnter = 0xfe34
	kEscape   = 0xff1b
	kSpace    = 0x20
	kA        = 0x61
)

func TestKeyOf(t *testing.T) {
	for keyval, want := range map[uint]hudmodel.Key{
		kReturn: hudmodel.KeyEnter, kKPEnter: hudmodel.KeyEnter, kISOEnter: hudmodel.KeyEnter,
		kEscape: hudmodel.KeyEscape, kSpace: hudmodel.KeyUnknown, kA: hudmodel.KeyUnknown,
	} {
		if got := layout.KeyOf(keyval); got != want {
			t.Errorf("KeyOf(%#x) = %d, want %d", keyval, got, want)
		}
	}
}

func TestHeldReportsRepeatsUntilRelease(t *testing.T) {
	var h layout.Held
	if h.Press(kReturn) {
		t.Fatal("first press reported as repeat")
	}
	if !h.Press(kReturn) || !h.Press(kReturn) {
		t.Fatal("auto-repeat not reported")
	}
	if h.Press(kEscape) {
		t.Fatal("another key reported as repeat")
	}
	h.Release(kReturn)
	if h.Press(kReturn) {
		t.Fatal("press after release reported as repeat")
	}
	h.Reset()
	if h.Press(kReturn) || h.Press(kEscape) {
		t.Fatal("press after reset reported as repeat")
	}
}

type recorder struct {
	submitted []string
	answers   []string
	cancels   int
	resumes   int
}

func (r *recorder) Submit(text string) { r.submitted = append(r.submitted, text) }
func (r *recorder) Answer(id string, allow bool) {
	v := "deny"
	if allow {
		v = "allow"
	}
	r.answers = append(r.answers, id+":"+v)
}
func (r *recorder) Cancel() { r.cancels++ }
func (r *recorder) Resume() { r.resumes++ }

// press runs one key through the same path the HUD uses: the held guard, the key map, then
// the model.
func press(m *hudmodel.Model, h *layout.Held, keyval uint, text string) {
	repeat := h.Press(keyval)
	if key := layout.KeyOf(keyval); key != hudmodel.KeyUnknown {
		m.HandleKey(hudmodel.KeyPress{Key: key, Text: text, Repeat: repeat})
	}
}

func newModel(r *recorder) *hudmodel.Model {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	return hudmodel.New(core.Status{State: core.StateIdle}, r, func() time.Time {
		now = now.Add(time.Second) // every question is past the allow delay when it is answered
		return now
	})
}

func ask(m *hudmodel.Model, id string) {
	m.Apply(core.Event{Kind: core.EvState, Turn: 1, State: core.StateWaiting})
	m.Apply(core.Event{Kind: core.EvApprovalRequested, Turn: 1, Approval: &core.Approval{ID: id, Title: "Run a command?", Detail: "ls"}})
}

func TestHeldEnterAnswersOnce(t *testing.T) {
	r := &recorder{}
	m := newModel(r)
	ask(m, "a1")
	var h layout.Held
	press(m, &h, kReturn, "")
	press(m, &h, kReturn, "") // auto-repeat
	h.Release(kReturn)
	press(m, &h, kReturn, "") // a second press, but already answered
	if len(r.answers) != 1 || r.answers[0] != "a1:allow" {
		t.Fatalf("answers = %v, want one allow", r.answers)
	}
	if s := layout.Present(m.View()); s.Approval.Enabled || s.Keyboard != layout.KeyboardNone {
		t.Fatalf("answered question still enabled %v keyboard %d", s.Approval.Enabled, s.Keyboard)
	}
}

func TestEscapeDeniesTheQuestionOnScreen(t *testing.T) {
	r := &recorder{}
	m := newModel(r)
	ask(m, "a7")
	var h layout.Held
	press(m, &h, kEscape, "")
	if len(r.answers) != 1 || r.answers[0] != "a7:deny" {
		t.Fatalf("answers = %v", r.answers)
	}
}

func TestStaleIDNeverReachesTheController(t *testing.T) {
	r := &recorder{}
	m := newModel(r)
	ask(m, "a1")
	shown := layout.Present(m.View()).Approval
	m.Apply(core.Event{Kind: core.EvApprovalResolved, Turn: 1, Approval: &core.Approval{ID: "a1"}})
	ask(m, "a2") // a new question replaces it before the click lands
	m.Answer(shown.ID, true)
	if len(r.answers) != 0 {
		t.Fatalf("stale click answered %v", r.answers)
	}
}

func TestEntryEnterSubmitsVerbatimAndEscapeDismisses(t *testing.T) {
	r := &recorder{}
	m := newModel(r)
	var h layout.Held
	m.OpenEntry()
	press(m, &h, kReturn, "   ") // whitespace only is not a request
	h.Release(kReturn)
	if len(r.submitted) != 0 || !layout.Present(m.View()).Entry {
		t.Fatalf("blank submit = %v", r.submitted)
	}
	press(m, &h, kReturn, "  open <b>files</b> & go  ")
	if len(r.submitted) != 1 || r.submitted[0] != "  open <b>files</b> & go  " {
		t.Fatalf("submitted = %q", r.submitted)
	}
	if s := layout.Present(m.View()); s.Entry || s.Keyboard != layout.KeyboardNone {
		t.Fatalf("after submit entry %v keyboard %d", s.Entry, s.Keyboard)
	}

	m2 := newModel(r)
	m2.OpenEntry()
	var h2 layout.Held
	press(m2, &h2, kEscape, "")
	if s := layout.Present(m2.View()); s.Shape != layout.Hidden || s.Keyboard != layout.KeyboardNone {
		t.Fatalf("after escape = shape %d keyboard %d", s.Shape, s.Keyboard)
	}
}
