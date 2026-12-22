package winhud

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/settings"
)

// formCtl is the demo controller with a refusal switch and held model requests.
type formCtl struct {
	*fake.Controller
	refuse error
	asked  []core.AgentKind
}

func (c *formCtl) UpdateSettings(s core.Settings) error {
	if c.refuse != nil {
		return c.refuse
	}
	return c.Controller.UpdateSettings(s)
}

func (c *formCtl) ListModels(a core.AgentKind) { c.asked = append(c.asked, a) }

func newForm(t *testing.T) (*formCtl, *settings.Model, *[]core.Settings) {
	t.Helper()
	c := &formCtl{Controller: fake.New()}
	applied := &[]core.Settings{}
	m := settings.NewModel(c, func(s core.Settings) { *applied = append(*applied, s) })
	m.Open()
	return c, m, applied
}

func TestSettingsControlsAreUniqueAndCoverEveryChoice(t *testing.T) {
	seen := map[ctlID]ctlSpec{}
	mnemonics := map[byte]ctlID{}
	for _, s := range settingsControls() {
		if _, dup := seen[s.id]; dup {
			t.Fatalf("control %d listed twice", s.id)
		}
		seen[s.id] = s
		if i := strings.IndexByte(s.text, '&'); i >= 0 {
			k := s.text[i+1] | 0x20
			if other, dup := mnemonics[k]; dup {
				t.Errorf("Alt+%c is both control %d and %d", k, other, s.id)
			}
			mnemonics[k] = s.id
		}
	}
	for _, g := range choiceGroups() {
		for i, o := range g.options {
			s := seen[g.first+ctlID(i)]
			if s.kind != kindRadio || s.text != copybook.Text(o.Label) {
				t.Errorf("option %q is control %+v", o.Value, s)
			}
		}
	}
	for _, id := range []ctlID{ctlSave, ctlDiscard, ctlDismiss, ctlRetry, ctlTakeover, ctlOverlay, ctlSearchLabel, ctlLanguageLabel, ctlFollowUpLabel} {
		if !strings.Contains(seen[id].text, "&") {
			t.Errorf("control %d %q has no mnemonic", id, seen[id].text)
		}
	}
}

func TestSettingsStatesFollowTheDraft(t *testing.T) {
	c, m, applied := newForm(t)
	st := settingsStates(m.View())
	if !st[ctlSave].disabled || !st[ctlDiscard].disabled || !st[ctlApplied].hidden || !st[ctlYoloWarning].hidden {
		t.Fatalf("clean page: %+v %+v", st[ctlSave], st[ctlYoloWarning])
	}
	if !st[ctlAgent0].checked || !st[ctlEffort0].checked || !st[ctlApprove0].checked || !st[ctlEdge0].checked {
		t.Fatal("the defaults are not checked")
	}
	if st[ctlFollowUp].text != "3m0s" {
		t.Fatalf("follow-up = %q", st[ctlFollowUp].text)
	}

	settingsClick(m, ctlApprove3, true) // Yolo
	settingsClick(m, ctlEdge1, true)
	settingsClick(m, ctlEffort3, true)
	settingsClick(m, ctlTakeover, false)
	settingsClick(m, ctlOverlay, false)
	settingsText(m, ctlLanguage, "pt-BR")
	settingsText(m, ctlFollowUp, "90s")
	st = settingsStates(m.View())
	if st[ctlSave].disabled || st[ctlYoloWarning].hidden {
		t.Fatal("a dirty Yolo draft offers no save or warning")
	}
	if got := c.Settings(); got.Approvals == core.ApproveYolo {
		t.Fatal("a draft was written before Save")
	}
	settingsClick(m, ctlSave, false)
	got := c.Settings()
	if got.Approvals != core.ApproveYolo || got.HUDEdge != "bottom" || got.Effort != "high" || got.NeedTakeover ||
		got.ShowOverlay || got.Language != "pt-BR" || got.ContinueWithin.String() != "1m30s" {
		t.Fatalf("saved %+v", got)
	}
	if len(*applied) != 1 || (*applied)[0] != got {
		t.Fatalf("applied = %+v", *applied)
	}
	if st = settingsStates(m.View()); st[ctlApplied].hidden || !st[ctlSave].disabled {
		t.Fatal("a save does not say Applied")
	}
}

func TestSettingsRefusalKeepsTheDraftUntilDiscard(t *testing.T) {
	c, m, _ := newForm(t)
	settingsText(m, ctlFollowUp, "soon")
	settingsClick(m, ctlSave, false)
	st := settingsStates(m.View())
	if st[ctlFailure].hidden || !strings.HasPrefix(st[ctlFailure].text, copybook.SettingsSaveFailed("")) {
		t.Fatalf("failure line = %+v", st[ctlFailure])
	}
	c.refuse = errors.New("settings are locked")
	settingsText(m, ctlFollowUp, "5m")
	settingsClick(m, ctlSave, false)
	v := m.View()
	if !strings.Contains(v.Failed, "settings are locked") || v.Form.ContinueWithin != "5m" || !v.Dirty {
		t.Fatalf("after a refusal: %+v", v)
	}
	settingsClick(m, ctlDiscard, false)
	if v = m.View(); v.Failed != "" || v.Dirty || v.Form.ContinueWithin != "3m0s" {
		t.Fatalf("after discard: %+v", v)
	}
}

func TestSettingsExternalChangeAndNotice(t *testing.T) {
	c, m, _ := newForm(t)
	settingsText(m, ctlLanguage, "en")
	next := c.Settings()
	next.HUDEdge, next.Language = "bottom", "fr"
	if err := c.Controller.UpdateSettings(next); err != nil {
		t.Fatal(err)
	}
	m.Apply(core.Event{Kind: core.EvSettings})
	v := m.View()
	if v.Form.HUDEdge != "bottom" || v.Form.Language != "en" {
		t.Fatalf("rebase: %+v", v.Form)
	}
	m.Apply(core.Event{Kind: core.EvNotice, Text: "Couldn't write settings"})
	if st := settingsStates(m.View()); st[ctlNotice].hidden || st[ctlDismiss].hidden {
		t.Fatal("the notice is not shown")
	}
	settingsClick(m, ctlDismiss, false)
	if st := settingsStates(m.View()); !st[ctlNotice].hidden {
		t.Fatal("Dismiss left the notice")
	}
}

func TestSettingsModelList(t *testing.T) {
	c, m, _ := newForm(t)
	if !slices.Equal(c.asked, []core.AgentKind{core.AgentClaude}) {
		t.Fatalf("asked %v", c.asked)
	}
	if l := modelsOf(m.View()); len(l.rows) != 1 || l.selected != 0 {
		t.Fatalf("before the reply: %+v", l)
	}
	m.Apply(core.Event{Kind: core.EvModels, Models: &core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{
		{ID: "opus", Name: "Opus", Default: true}, {ID: "sonnet", Name: "Sonnet"}}}})
	l := modelsOf(m.View())
	if !slices.Equal(l.ids, []string{"", "opus", "sonnet"}) || !strings.Contains(l.rows[2], "sonnet") {
		t.Fatalf("list %+v", l)
	}
	m.SetModel("sonnet")
	settingsText(m, ctlSearch, "opus")
	if l = modelsOf(m.View()); l.selected != -1 || len(l.ids) != 2 {
		t.Fatalf("searched: %+v", l)
	}
	if st := settingsStates(m.View()); st[ctlModelNote].text != copybook.Text(copybook.SettingsModelHiddenBySearch) {
		t.Fatalf("note %q", st[ctlModelNote].text)
	}
	settingsText(m, ctlSearch, "zzz")
	if st := settingsStates(m.View()); st[ctlNoMatches].hidden {
		t.Fatal("no-matches note hidden")
	}

	// OpenCode has no effort, clears the model and asks for its own list.
	settingsClick(m, ctlAgent2, true)
	st := settingsStates(m.View())
	if !st[ctlEffort0].hidden || !st[ctlEffortLabel].hidden || m.View().Form.Model != "" {
		t.Fatal("OpenCode kept effort or a model")
	}
	m.Apply(core.Event{Kind: core.EvModels, Models: &core.ModelList{Agent: core.AgentOpenCode, Err: "opencode isn't installed"}})
	if st = settingsStates(m.View()); st[ctlRetry].hidden {
		t.Fatal("no Retry after a failed list")
	}
	asked := len(c.asked)
	settingsClick(m, ctlRetry, false)
	settingsClick(m, ctlRetry, false)
	if len(c.asked) != asked+1 {
		t.Fatalf("retries asked %d times, want once while in flight", len(c.asked)-asked)
	}
	// A reply nobody is waiting for changes nothing.
	if m.Apply(core.Event{Kind: core.EvModels, Models: &core.ModelList{Agent: core.AgentCodex}}) {
		t.Fatal("an unasked reply changed the view")
	}
}

type fixedMeasure struct{}

func (fixedMeasure) height(ctlID, int) int { return 16 }
func (fixedMeasure) width(ctlID) int       { return 120 }

func TestSettingsLayoutWrapsScalesAndSkipsHidden(t *testing.T) {
	none := func(ctlID) bool { return false }
	one := scale{dpi: baseDPI}
	wide := layoutSettings(900, one, 16, 20, none, fixedMeasure{})
	narrow := layoutSettings(350, one, 16, 20, none, fixedMeasure{})
	if wide.rects[ctlEffort0].y0 != wide.rects[ctlEffort3].y0 {
		t.Error("a wide window wrapped the effort choices")
	}
	if narrow.rects[ctlEffort0].y0 == narrow.rects[ctlEffort5].y0 || narrow.content <= wide.content {
		t.Error("a narrow window did not wrap the effort choices")
	}
	for id, r := range narrow.rects {
		if r.x0 < 0 || r.x1 > 350 || r.empty() {
			t.Errorf("control %d at %+v leaves a 350 wide window", id, r)
		}
	}
	double := layoutSettings(1800, scale{dpi: 2 * baseDPI}, 32, 40, none, fixedMeasure{})
	if double.rects[ctlSave].h() <= wide.rects[ctlSave].h() {
		t.Error("controls did not scale with the DPI")
	}
	hidden := layoutSettings(900, one, 16, 20, func(id ctlID) bool { return id == ctlNotice || id == ctlEffort0 }, fixedMeasure{})
	if _, ok := hidden.rects[ctlDismiss]; ok {
		t.Error("Dismiss placed without a notice")
	}
	if _, ok := hidden.rects[ctlEffort0]; ok || hidden.top >= wide.top {
		t.Error("hidden controls still take room")
	}
}

func TestSettingsScrollAndReveal(t *testing.T) {
	if scrollTo(500, 300, 100) != 200 || scrollTo(-5, 300, 100) != 0 || scrollTo(5, 50, 100) != 0 {
		t.Error("scrollTo does not clamp")
	}
	if reveal(100, 100, pxRect{0, 20, 10, 40}) != 20 || reveal(0, 100, pxRect{0, 150, 10, 170}) != 70 ||
		reveal(30, 100, pxRect{0, 50, 10, 60}) != 30 {
		t.Error("reveal does not bring the control into view")
	}
}
