package winhud

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// mono measures every rune at a fixed advance per font: 7 px for the 13 and 14 px roles, 6 px
// for meta, 8 px for mono. It counts calls and measured runes, as a GDI measurer would cost.
type mono struct{ calls, runes int }

func (m *mono) Advance(s string, f Font) int {
	m.calls++
	n := utf8.RuneCountInString(s)
	m.runes += n
	switch f {
	case FontMeta:
		return 6 * n
	case FontMono:
		return 8 * n
	}
	return 7 * n
}

// compose prepares one frame without a cache, as Composer.Update does on a change.
func compose(v hudmodel.View, m Measurer, b Bounds) Frame {
	return composeScene(layout.Present(v), v.State, m, b)
}

var allStates = []core.State{
	core.StateIdle, core.StateListening, core.StateTranscribing, core.StateThinking,
	core.StateActing, core.StateWaiting, core.StatePaused, core.StateDone, core.StateError,
}

var yoloLabel = copybook.Text(copybook.HUDYolo)

func overlaps(a, b layout.Rect) bool {
	return !a.Empty() && !b.Empty() && a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

func inside(r layout.Rect, w, h int) bool {
	return r.X >= 0 && r.Y >= 0 && r.X+r.W <= w && r.Y+r.H <= h
}

// checkFrame asserts the layout invariants every frame keeps: everything inside the capsule,
// every line fits its box, no two texts, buttons or the dot overlap, button labels inside
// their buttons.
func checkFrame(t *testing.T, name string, f Frame, m Measurer) {
	t.Helper()
	if f.Empty() {
		if len(f.Texts)+len(f.Buttons)+len(f.Fills) != 0 {
			t.Errorf("%s: empty frame draws %d texts, %d buttons", name, len(f.Texts), len(f.Buttons))
		}
		return
	}
	var boxes []layout.Rect
	var what []string
	if !f.Dot.Empty() {
		boxes, what = append(boxes, f.Dot), append(what, "dot")
	}
	for _, tx := range f.Texts {
		if tx.S == "" {
			t.Errorf("%s: empty text at %+v", name, tx.Box)
		}
		if !inside(tx.Box, f.W, f.H) {
			t.Errorf("%s: text %q at %+v outside %dx%d", name, tx.S, tx.Box, f.W, f.H)
		}
		if aw := m.Advance(tx.S, tx.Font); aw > tx.Box.W {
			t.Errorf("%s: text %q is %d wide in a %d box", name, tx.S, aw, tx.Box.W)
		}
		boxes, what = append(boxes, tx.Box), append(what, "text "+tx.S)
	}
	for _, b := range f.Buttons {
		if !inside(b.Box, f.W, f.H) {
			t.Errorf("%s: button %q at %+v outside %dx%d", name, b.Label.S, b.Box, f.W, f.H)
		}
		lb := b.Label.Box
		if lb.X < b.Box.X || lb.X+lb.W > b.Box.X+b.Box.W || m.Advance(b.Label.S, b.Label.Font) > lb.W {
			t.Errorf("%s: label %q does not fit button %+v", name, b.Label.S, b.Box)
		}
		boxes, what = append(boxes, b.Box), append(what, "button "+b.Label.S)
	}
	for _, fl := range f.Fills {
		if !inside(fl.Box, f.W, f.H) {
			t.Errorf("%s: fill %+v outside", name, fl.Box)
		}
	}
	for i := range boxes {
		for j := i + 1; j < len(boxes); j++ {
			if overlaps(boxes[i], boxes[j]) {
				t.Errorf("%s: %s %+v overlaps %s %+v", name, what[i], boxes[i], what[j], boxes[j])
			}
		}
	}
}

func texts(f Frame) []string {
	var ss []string
	for _, tx := range f.Texts {
		ss = append(ss, tx.S)
	}
	return ss
}

func hasText(f Frame, s string) bool {
	for _, tx := range f.Texts {
		if tx.S == s {
			return true
		}
	}
	return false
}

func button(f Frame, a Action) (Button, bool) {
	for _, b := range f.Buttons {
		if b.Target.Action == a {
			return b, true
		}
	}
	return Button{}, false
}

func actions(f Frame) []Action {
	var as []Action
	for _, b := range f.Buttons {
		as = append(as, b.Target.Action)
	}
	return as
}

// fullView is a view of st with every field the state can show filled in.
func fullView(st core.State) hudmodel.View {
	v := hudmodel.View{Visible: true, State: st, Stable: "open the", Tentative: "browser",
		UserMessage: "open the browser", Reason: "Mouse moved"}
	switch st {
	case core.StateActing:
		v.HasStep, v.StepCount, v.Step = true, 2, hudmodel.Step{ID: "s2", Title: "Clicking Save"}
	case core.StateWaiting:
		v.HasApproval = true
		v.Approval = hudmodel.Approval{ID: "a1", Title: "Send the email", Risk: "Sends a message", Detail: "to: ana@example.com"}
	case core.StateDone:
		v.AssistantMessage, v.AssistantComplete = "All set.\nSaved.", true
		v.HasUsage, v.Usage = true, core.Usage{Steps: 3}
	case core.StateError:
		v.Error = "Claude isn't running"
	}
	return v
}

func TestEveryStateWithAndWithoutYolo(t *testing.T) {
	for _, st := range allStates {
		for _, yolo := range []bool{false, true} {
			for _, visible := range []bool{true, false} {
				v := fullView(st)
				v.Visible, v.Yolo = visible, yolo
				name := fmt.Sprintf("%s yolo=%v visible=%v", st, yolo, visible)
				m := &mono{}
				f := compose(v, m, Bounds{W: 1920, H: 1080})
				checkFrame(t, name, f, m)
				if f.Scene != layout.Present(v) {
					t.Errorf("%s: frame does not carry layout.Present's scene", name)
				}
				if got := hasText(f, yoloLabel); got != yolo {
					t.Errorf("%s: Yolo marker shown %v: %q", name, got, texts(f))
				}
				if !visible {
					if f.Empty() == yolo {
						t.Errorf("%s: hidden view composes %dx%d", name, f.W, f.H)
					}
					if len(f.Buttons) != 0 {
						t.Errorf("%s: a hidden view has buttons %v", name, actions(f))
					}
					if yolo && (f.H != style.IslandH || len(f.Texts) != 1) {
						t.Errorf("%s: idle Yolo is the %d high island with only the marker, got %dx%d %q", name, style.IslandH, f.W, f.H, texts(f))
					}
					continue
				}
				if !f.Complete {
					t.Errorf("%s: a short frame is incomplete", name)
				}
				if st == core.StateIdle {
					continue
				}
				if f.Scene.Stable != "" || f.Scene.Tentative != "" {
					// Live words replace the status label in the header.
					if !hasText(f, "open the") || !hasText(f, "browser") || hasText(f, f.Scene.Label) {
						t.Errorf("%s: header %q, want the live words instead of %q", name, texts(f), f.Scene.Label)
					}
				} else if f.Scene.Label == "" || !hasText(f, f.Scene.Label) {
					t.Errorf("%s: header label %q missing: %q", name, f.Scene.Label, texts(f))
				}
			}
		}
	}
}

func TestEmptyLiveWordsShowTheStatus(t *testing.T) {
	for _, st := range []core.State{core.StateListening, core.StateTranscribing} {
		for _, yolo := range []bool{false, true} {
			v := hudmodel.View{Visible: true, State: st, Yolo: yolo}
			m := &mono{}
			f := compose(v, m, Bounds{W: 1920})
			checkFrame(t, string(st), f, m)
			if want := copybook.Text(labelKey(st)); !hasText(f, want) || hasText(f, yoloLabel) != yolo {
				t.Errorf("%s yolo=%v: %q, want %q", st, yolo, texts(f), want)
			}
		}
	}
}

func labelKey(st core.State) copybook.Key {
	return map[core.State]copybook.Key{
		core.StateListening: copybook.HUDListening, core.StateTranscribing: copybook.HUDTranscribing,
		core.StateThinking: copybook.HUDThinking, core.StateActing: copybook.HUDActing,
		core.StateWaiting: copybook.HUDWaiting, core.StatePaused: copybook.HUDPaused,
		core.StateDone: copybook.HUDDone, core.StateError: copybook.HUDError,
	}[st]
}

func TestControlsPerState(t *testing.T) {
	cases := []struct {
		st   core.State
		want []Action
	}{
		{core.StateListening, []Action{ActionStop}},
		{core.StateTranscribing, []Action{ActionStop}},
		{core.StateThinking, []Action{ActionStop}},
		{core.StateActing, []Action{ActionStop}},
		{core.StateWaiting, []Action{ActionDeny, ActionAllow}},
		{core.StatePaused, []Action{ActionStop, ActionResume}},
		{core.StateDone, []Action{ActionClose}},
		{core.StateError, []Action{ActionClose}},
	}
	for _, c := range cases {
		f := compose(fullView(c.st), &mono{}, Bounds{W: 1920})
		if got := actions(f); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s: actions %v, want %v", c.st, got, c.want)
		}
		if c.st == core.StateWaiting {
			continue
		}
		for _, b := range f.Buttons {
			if b.Target.ApprovalID != "" {
				t.Errorf("%s: %v carries approval %q", c.st, b.Target.Action, b.Target.ApprovalID)
			}
		}
	}
}

func TestStateColorsUseReadableRoles(t *testing.T) {
	f := compose(fullView(core.StateThinking), &mono{}, Bounds{})
	c, _ := style.Accent(core.StateThinking)
	if f.DotColor != c.Dot {
		t.Errorf("dot %v, want the dot role %v", f.DotColor, c.Dot)
	}
	if f.Texts[0].S != copybook.Text(copybook.HUDThinking) || f.Texts[0].Color != c.Text {
		t.Errorf("status label %+v, want %v", f.Texts[0], c.Text)
	}
	idle := compose(hudmodel.View{Yolo: true}, &mono{}, Bounds{})
	if idle.DotColor != style.HUDMuted {
		t.Errorf("idle Yolo dot %v, want muted", idle.DotColor)
	}
	allow, _ := button(compose(fullView(core.StateWaiting), &mono{}, Bounds{}), ActionAllow)
	if !allow.Primary || allow.Fill != style.HUDPrimaryFill || allow.Label.Color != style.HUDPrimaryText {
		t.Errorf("Allow is not the primary action: %+v", allow)
	}
}

func TestYoloReservedWithLongContent(t *testing.T) {
	long := strings.Repeat("Rechnungsprüfungsausschussvorsitzende ", 20)
	views := map[string]hudmodel.View{
		"words":      {Visible: true, State: core.StateListening, Stable: long, Tentative: long},
		"step":       {Visible: true, State: core.StateActing, HasStep: true, StepCount: 1234, Step: hudmodel.Step{Title: long}},
		"approval":   {Visible: true, State: core.StateWaiting, HasApproval: true, Approval: hudmodel.Approval{ID: "a", Title: long, Risk: long, Detail: long}},
		"reply":      {Visible: true, State: core.StateDone, AssistantMessage: long},
		"notice":     {Visible: true, Notice: long},
		"hidden":     {Visible: false, State: core.StateActing, Notice: long},
		"transition": {Visible: true, State: core.StateThinking, UserMessage: long, Notice: long},
	}
	for name, v := range views {
		v.Yolo = true
		// 54 is the marker alone at mono's 6 px meta advance; 70 is the marker with less than
		// its padding; 100 drops the dot and controls.
		for _, mw := range []int{0, 54, 70, 100, 160, 260, 320, 480, 1920} {
			m := &mono{}
			f := compose(v, m, Bounds{W: mw, H: 600})
			n := fmt.Sprintf("%s on %d", name, mw)
			checkFrame(t, n, f, m)
			if !hasText(f, yoloLabel) {
				t.Errorf("%s: exact %q missing: %q", n, yoloLabel, texts(f))
			}
			if mw > 0 && f.W > mw {
				t.Errorf("%s: capsule %d wider than the monitor", n, f.W)
			}
		}
	}
	// Below the marker's own width the capsule keeps the marker whole rather than cut it.
	f := compose(hudmodel.View{Yolo: true}, &mono{}, Bounds{W: 10})
	if !hasText(f, yoloLabel) || f.W != (&mono{}).Advance(yoloLabel, FontMeta) {
		t.Errorf("on a 10 px monitor: %dx%d %q", f.W, f.H, texts(f))
	}
}

func TestNarrowHeaderGivesWayInOrder(t *testing.T) {
	m := &mono{}
	v := hudmodel.View{Visible: true, State: core.StateActing, Yolo: true, StepCount: 12, HasStep: true,
		Step: hudmodel.Step{Title: "Abrindo as configurações de rede"}}
	yoloW, countW := m.Advance(yoloLabel, FontMeta), m.Advance(copybook.StepN(12), FontMeta)
	stopW := m.Advance(copybook.Text(copybook.HUDStop), FontLabel) + 2*buttonPadX
	all := 2*padX + style.StatusDot + yoloW + countW + stopW + 3*gap
	cases := []struct {
		w                   int
		count, dot, control bool
	}{
		{all, true, true, true},
		{all - 1, false, true, true},
		{all - countW - gap - 1, false, false, true},
		{2*padX + yoloW + stopW + gap - 1, false, false, false},
	}
	for _, c := range cases {
		f := compose(v, m, Bounds{W: c.w})
		checkFrame(t, fmt.Sprint(c.w), f, m)
		_, stop := button(f, ActionStop)
		if f.W > c.w || hasText(f, copybook.StepN(12)) != c.count || f.Dot.Empty() == c.dot || stop != c.control || !hasText(f, yoloLabel) {
			t.Errorf("on %d: %dx%d count=%v dot=%v stop=%v %q", c.w, f.W, f.H,
				hasText(f, copybook.StepN(12)), !f.Dot.Empty(), stop, texts(f))
		}
	}
}

func TestNarrowMonitors(t *testing.T) {
	for _, st := range allStates {
		for _, mw := range []int{1, 60, 120, 200, 260, 320, 360, 480, 1920} {
			for _, yolo := range []bool{false, true} {
				v := fullView(st)
				v.Yolo = yolo
				v.AssistantMessage = strings.Repeat("palavra ", 80)
				m := &mono{}
				f := compose(v, m, Bounds{W: mw, H: 800})
				name := fmt.Sprintf("%s on %d yolo=%v", st, mw, yolo)
				checkFrame(t, name, f, m)
				if f.W > mw && (!yolo || f.W > m.Advance(yoloLabel, FontMeta)) {
					t.Errorf("%s: capsule %d wider than the monitor", name, f.W)
				}
				if mw >= 480 && f.W > mw-2*layout.OutputInset {
					t.Errorf("%s: capsule %d ignores the output inset", name, f.W)
				}
				if st == core.StateWaiting && mw >= 200 && !f.Complete {
					t.Errorf("%s: a short decision is incomplete", name)
				}
				// Allow never survives without Deny: the primary is the first to go.
				_, allow := button(f, ActionAllow)
				_, deny := button(f, ActionDeny)
				if allow && !deny {
					t.Errorf("%s: Allow without Deny", name)
				}
			}
		}
	}
}

func TestApprovalButtonsAnswerTheirQuestion(t *testing.T) {
	v := fullView(core.StateWaiting)
	f := compose(v, &mono{}, Bounds{W: 1920})
	allow, ok := button(f, ActionAllow)
	deny, ok2 := button(f, ActionDeny)
	if !ok || !ok2 || allow.Target.ApprovalID != "a1" || deny.Target.ApprovalID != "a1" {
		t.Fatalf("buttons not bound to a1: %+v", f.Buttons)
	}
	// The decision's context is on screen with its buttons.
	for _, want := range []string{"Send the email", "Sends a message", "to: ana@example.com"} {
		if !hasText(f, want) {
			t.Errorf("decision context %q missing: %q", want, texts(f))
		}
	}
	if len(f.Fills) != 1 || !hasText(f, "to: ana@example.com") {
		t.Errorf("the command is not in its box: %+v", f.Fills)
	}
	if got, ok := f.Hit(allow.Box.X+1, allow.Box.Y+1); !ok || got != allow.Target {
		t.Errorf("hit inside Allow = %+v %v", got, ok)
	}
	if !f.Answerable("a1") || f.Answerable("a2") || f.Answerable("") {
		t.Error("Answerable does not follow the displayed question")
	}
	// Enter and Escape are not available to a no-activate capsule; nothing else answers.
	for _, b := range f.Buttons {
		if isAnswer(b.Target.Action) != (b.Target.ApprovalID != "") {
			t.Errorf("%v has approval id %q", b.Target.Action, b.Target.ApprovalID)
		}
	}
}

func TestDeadApprovalsHaveNoAnswerButtons(t *testing.T) {
	base := fullView(core.StateWaiting)
	answered, expired, paused, done := base, base, base, base
	answered.Approval.Answered = true
	expired.Approval.Expired = true
	paused.State = core.StatePaused
	done.State = core.StateDone
	for name, v := range map[string]hudmodel.View{"answered": answered, "expired": expired, "paused": paused, "done": done} {
		f := compose(v, &mono{}, Bounds{W: 1920})
		checkFrame(t, name, f, &mono{})
		for _, b := range f.Buttons {
			if isAnswer(b.Target.Action) {
				t.Errorf("%s: %v button on a dead question", name, b.Target.Action)
			}
		}
		if f.Answerable("a1") {
			t.Errorf("%s: a1 still answerable", name)
		}
		if !hasText(f, "Send the email") {
			t.Errorf("%s: the decision's title is gone: %q", name, texts(f))
		}
	}
	// An answered question waiting for its resolution still lets the turn be stopped.
	f := compose(answered, &mono{}, Bounds{W: 1920})
	if got := actions(f); fmt.Sprint(got) != fmt.Sprint([]Action{ActionStop}) {
		t.Errorf("answered: actions %v, want [Stop]", got)
	}
	if got := actions(compose(paused, &mono{}, Bounds{W: 1920})); fmt.Sprint(got) != fmt.Sprint([]Action{ActionStop, ActionResume}) {
		t.Errorf("paused with a question: actions %v, want Stop and Resume", got)
	}
}

func TestStalePressNeverAnswers(t *testing.T) {
	m := &mono{}
	a1 := fullView(core.StateWaiting)
	f1 := compose(a1, m, Bounds{W: 1920})
	allow1, _ := button(f1, ActionAllow)
	x, y := allow1.Box.X+2, allow1.Box.Y+2
	press, ok := f1.Hit(x, y)
	if !ok {
		t.Fatal("no press on Allow")
	}
	if got, ok := f1.Resolve(press, x, y); !ok || got != (Target{Action: ActionAllow, ApprovalID: "a1"}) {
		t.Fatalf("a press and release on Allow = %+v %v", got, ok)
	}

	// The question is replaced under the pointer by one with the same layout.
	a2 := a1
	a2.Approval.ID = "a2"
	f2 := compose(a2, m, Bounds{W: 1920})
	allow2, _ := button(f2, ActionAllow)
	if allow2.Box != allow1.Box {
		t.Fatalf("fixture: Allow moved %+v -> %+v", allow1.Box, allow2.Box)
	}
	if got, ok := f2.Resolve(press, x, y); ok {
		t.Errorf("a press on a1 answered on the a2 frame: %+v", got)
	}
	if got, ok := f2.Hit(x, y); !ok || got.ApprovalID != "a2" {
		t.Errorf("a fresh press on a2 = %+v %v", got, ok)
	}

	// Answered, expired and paused frames take nothing.
	for name, mut := range map[string]func(*hudmodel.View){
		"answered": func(v *hudmodel.View) { v.Approval.Answered = true },
		"expired":  func(v *hudmodel.View) { v.Approval.Expired = true },
		"paused":   func(v *hudmodel.View) { v.State = core.StatePaused },
	} {
		v := a1
		mut(&v)
		f := compose(v, m, Bounds{W: 1920})
		if got, ok := f.Resolve(press, x, y); ok {
			t.Errorf("%s: stale press resolved to %+v", name, got)
		}
	}
	// A press that began on Deny and was released on Allow is no click.
	deny, _ := button(f1, ActionDeny)
	dp, _ := f1.Hit(deny.Box.X+1, deny.Box.Y+1)
	if got, ok := f1.Resolve(dp, x, y); ok {
		t.Errorf("Deny press released on Allow resolved to %+v", got)
	}
	if _, ok := f1.Resolve(Target{}, x, y); ok {
		t.Error("a release without a press resolved")
	}
	if _, ok := (*Frame)(nil).Resolve(press, x, y); ok {
		t.Error("a nil frame resolved")
	}
}

func TestHitRefusesButtonsOfAnUnanswerableScene(t *testing.T) {
	f := compose(fullView(core.StateWaiting), &mono{}, Bounds{W: 1920})
	allow, _ := button(f, ActionAllow)
	f.Scene.Approval.Enabled = false // a frame whose buttons outlived their question
	if got, ok := f.Hit(allow.Box.X+1, allow.Box.Y+1); ok {
		t.Errorf("hit on a disabled question = %+v", got)
	}
	f.Scene.Approval.Enabled, f.Scene.Approval.ID = true, "other"
	if got, ok := f.Hit(allow.Box.X+1, allow.Box.Y+1); ok {
		t.Errorf("hit with a different displayed question = %+v", got)
	}
}

func TestHitEdgesAndGaps(t *testing.T) {
	f := compose(fullView(core.StateWaiting), &mono{}, Bounds{W: 1920})
	deny, _ := button(f, ActionDeny)
	allow, _ := button(f, ActionAllow)
	if deny.Box.X+deny.Box.W >= allow.Box.X {
		t.Fatalf("no gap between Deny %+v and Allow %+v", deny.Box, allow.Box)
	}
	r := allow.Box
	in := [][2]int{{r.X, r.Y}, {r.X + r.W - 1, r.Y}, {r.X, r.Y + r.H - 1}, {r.X + r.W - 1, r.Y + r.H - 1}}
	for _, p := range in {
		if got, ok := f.Hit(p[0], p[1]); !ok || got.Action != ActionAllow {
			t.Errorf("corner %v of Allow = %+v %v", p, got, ok)
		}
	}
	out := [][2]int{{r.X - 1, r.Y}, {r.X + r.W, r.Y}, {r.X, r.Y - 1}, {r.X, r.Y + r.H}, {-1, -1}, {f.W, f.H}, {1 << 30, r.Y}}
	for _, p := range out {
		if got, ok := f.Hit(p[0], p[1]); ok && got.Action == ActionAllow {
			t.Errorf("point %v just outside Allow hits it", p)
		}
	}
	for x := deny.Box.X + deny.Box.W; x < allow.Box.X; x++ {
		if got, ok := f.Hit(x, allow.Box.Y+1); ok {
			t.Errorf("the gap at x=%d hits %+v", x, got)
		}
	}
	if _, ok := f.Hit(f.Dot.X, f.Dot.Y); ok {
		t.Error("the status dot is a button")
	}
	for _, tx := range f.Texts {
		if _, ok := f.Hit(tx.Box.X, tx.Box.Y); ok {
			t.Errorf("text %q is clickable", tx.S)
		}
	}
	var empty Frame
	if _, ok := empty.Hit(0, 0); ok {
		t.Error("an empty frame hits")
	}
}

func TestWidthsFollowLayout(t *testing.T) {
	m := &mono{}
	cases := map[layout.Shape]hudmodel.View{
		layout.Island: {Visible: true, State: core.StateThinking},
		layout.Banner: {Visible: true, State: core.StateActing, HasStep: true, Step: hudmodel.Step{Title: "Clicking"}},
		layout.Panel:  fullView(core.StateDone),
	}
	for shape, v := range cases {
		f := compose(v, m, Bounds{W: 1920, H: 1080})
		if f.Scene.Shape != shape || f.W != layout.Width(shape, 1920) {
			t.Errorf("shape %d: %dx%d, want width %d", shape, f.W, f.H, layout.Width(shape, 1920))
		}
		if shape != layout.Panel && f.H != layout.Height(shape, 0, 1080) {
			t.Errorf("shape %d: height %d", shape, f.H)
		}
	}
}

func TestLongMultilingualFits(t *testing.T) {
	// Localized fixtures, not production copy: the phase 2 copybook is English-only.
	fixtures := map[string]string{
		"pt-BR":     "Transcrevendo a solicitação de configuração de notificações por e-mail… ação concluída",
		"pt-BR NFD": "Configurac\u0327a\u0303o da sessa\u0303o — ac\u0327a\u0303o",
		"de-DE":     "Donaudampfschifffahrtsgesellschaftskapitänsmützenabzeichenherstellungsbetrieb",
		"emoji":     "Pronto 👩🏽‍💻👨‍👩‍👧 ✔️ concluído",
		"cjk":       "設定を保存しています設定を保存しています設定を保存しています",
		"empty":     "",
		"spaces":    "   \t\n  ",
		"invalid":   "ok \xff\xfe \x00 \u202eevil\u202c",
	}
	for name, s := range fixtures {
		for _, st := range allStates {
			v := fullView(st)
			v.Yolo = true
			v.Stable, v.Tentative, v.Notice, v.Error, v.Reason, v.AssistantMessage = s, s, s, s, s, s
			v.Step.Title, v.Approval.Title, v.Approval.Risk, v.Approval.Detail = s, s, s, s
			for _, mw := range []int{320, 1920} {
				m := &mono{}
				f := compose(v, m, Bounds{W: mw, H: 900})
				n := fmt.Sprintf("%s %s on %d", name, st, mw)
				checkFrame(t, n, f, m)
				for _, tx := range f.Texts {
					if !utf8.ValidString(tx.S) || strings.ContainsAny(tx.S, "\x00\u202e\u202c\t\r") {
						t.Errorf("%s: unsafe text %q", n, tx.S)
					}
					if rs := []rune(tx.S); len(rs) > 0 && !clusterCut(append([]rune{'x'}, rs...), 1) {
						t.Errorf("%s: line %q starts with a detached mark", n, tx.S)
					}
				}
			}
		}
	}
}

func TestEntryPanelIsOnlyAHeader(t *testing.T) {
	m := &mono{}
	f := compose(hudmodel.View{Visible: true, EntryOpen: true}, m, Bounds{W: 1920})
	checkFrame(t, "entry", f, m)
	if f.H != style.CapsuleHeaderH+2*layout.Border {
		t.Errorf("entry panel %d high", f.H)
	}
	if got := actions(f); fmt.Sprint(got) != fmt.Sprint([]Action{ActionClose}) {
		t.Errorf("entry actions %v", got)
	}
}

func TestListeningKeepsNewestWords(t *testing.T) {
	v := hudmodel.View{Visible: true, State: core.StateListening, Stable: strings.Repeat("a", 3000) + " the end", Tentative: "more"}
	m := &mono{}
	f := compose(v, m, Bounds{W: 1920})
	checkFrame(t, "listening", f, m)
	if len(f.Texts) < 1 || !strings.HasPrefix(f.Texts[0].S, ellipsis) || !strings.HasSuffix(f.Texts[0].S, "the end") {
		t.Errorf("settled words %q do not keep their end", texts(f))
	}
}

func TestFontRoles(t *testing.T) {
	if FontLabel.Spec() != style.TypeStrong || FontTentative.Spec() != style.TypeStrong || FontBody.Spec() != style.TypeBody ||
		FontMeta.Spec() != style.TypeMeta || FontMono.Spec() != style.TypeMono {
		t.Error("font roles drifted from the style scale")
	}
	if !FontTentative.Italic() || FontLabel.Italic() || !FontMono.Monospace() || FontBody.Monospace() {
		t.Error("face flags wrong")
	}
}

func TestTakeoverWarningRidesInABusyPanel(t *testing.T) {
	warning := copybook.Text(copybook.HUDTakeoverOff)
	m := &mono{}
	v := fullView(core.StateWaiting)
	v.Health.Takeover = "add yourself to the input group"
	v.Notice = "Aviso"
	f := compose(v, m, Bounds{W: 1920, H: 1080})
	checkFrame(t, "takeover", f, m)
	if !hasText(f, warning) || !f.Complete || !allows(f) {
		t.Errorf("busy panel: %q complete=%v", texts(f), f.Complete)
	}
	// It never opens a panel on its own, and a resting panel does not carry it.
	island := hudmodel.View{Visible: true, State: core.StateThinking, Health: v.Health}
	done := fullView(core.StateDone)
	done.Health = v.Health
	for name, w := range map[string]hudmodel.View{"island": island, "done": done} {
		if f := compose(w, m, Bounds{W: 1920, H: 1080}); hasText(f, warning) {
			t.Errorf("%s shows the takeover warning: %q", name, texts(f))
		}
	}
	// On a short monitor it gives way before the notice.
	limit := func(h int) int { return layout.Height(layout.Panel, 1<<20, h) }
	h := 1080
	for limit(h) >= f.H {
		h--
	}
	short := compose(v, m, Bounds{W: 1920, H: h})
	if hasText(short, warning) || !hasText(short, "Aviso") {
		t.Errorf("at %d high: %q", h, texts(short))
	}
}
