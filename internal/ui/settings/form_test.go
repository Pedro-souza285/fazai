package settings

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// spyUpdater records UpdateSettings calls; err makes them fail without storing, like a real
// controller whose validation or in-memory apply rejected the settings.
type spyUpdater struct {
	calls int
	got   core.Settings
	err   error
}

func (s *spyUpdater) UpdateSettings(set core.Settings) error {
	s.calls++
	if s.err != nil {
		return s.err
	}
	s.got = set
	return nil
}

// checkDraft compares every editable field against the settings they should mirror.
// ContinueWithin is the text form of the duration.
func checkDraft(t *testing.T, f *Form, want core.Settings) {
	t.Helper()
	if got, wantAgent := effectiveAgent(f.Agent), effectiveAgent(want.Agent); got != wantAgent {
		t.Errorf("Agent = %q, want %q", got, wantAgent)
	}
	if f.Model != want.Model {
		t.Errorf("Model = %q, want %q", f.Model, want.Model)
	}
	if f.Effort != want.Effort {
		t.Errorf("Effort = %q, want %q", f.Effort, want.Effort)
	}
	if f.Approvals != want.Approvals {
		t.Errorf("Approvals = %q, want %q", f.Approvals, want.Approvals)
	}
	if f.NeedTakeover != want.NeedTakeover {
		t.Errorf("NeedTakeover = %v, want %v", f.NeedTakeover, want.NeedTakeover)
	}
	if f.ContinueWithin != want.ContinueWithin.String() {
		t.Errorf("ContinueWithin = %q, want %q", f.ContinueWithin, want.ContinueWithin.String())
	}
	if f.Language != want.Language {
		t.Errorf("Language = %q, want %q", f.Language, want.Language)
	}
	if f.ShowOverlay != want.ShowOverlay {
		t.Errorf("ShowOverlay = %v, want %v", f.ShowOverlay, want.ShowOverlay)
	}
	if f.HUDEdge != want.HUDEdge {
		t.Errorf("HUDEdge = %q, want %q", f.HUDEdge, want.HUDEdge)
	}
}

func TestDefaultsHydrateClean(t *testing.T) {
	f := newForm(core.DefaultSettings())
	checkDraft(t, f, core.DefaultSettings())
	if f.ContinueWithin != "3m0s" {
		t.Errorf("ContinueWithin = %q, want 3m0s", f.ContinueWithin)
	}
	if f.Dirty() {
		t.Error("hydrated form is dirty")
	}
}

func TestAllFieldsHydrate(t *testing.T) {
	set := core.Settings{
		Model:          "claude-opus-4-7",
		Effort:         "high",
		Approvals:      core.ApproveEverything,
		NeedTakeover:   false,
		ContinueWithin: 90 * time.Second,
		Language:       "pt-BR",
		ShowOverlay:    false,
		HUDEdge:        "bottom",
		SpeakReplies:   true,
	}
	f := newForm(set)
	checkDraft(t, f, set)
	if f.Dirty() {
		t.Error("hydrated form is dirty")
	}
}

// TestContinueWithinRoundTrip proves the text field is lossless for anything
// time.Duration.String can print, including sub-second and maximum values.
func TestContinueWithinRoundTrip(t *testing.T) {
	for _, d := range []time.Duration{
		0,
		999 * time.Millisecond,
		1500 * time.Millisecond,
		45 * time.Second,
		3 * time.Minute,
		time.Duration(1<<63 - 1), // "2562047h47m16.854775807s"
	} {
		set := core.DefaultSettings()
		set.ContinueWithin = d
		f := newForm(set)
		if f.ContinueWithin != d.String() {
			t.Errorf("ContinueWithin(%v) = %q, want %q", d, f.ContinueWithin, d.String())
		}
		got, err := f.settings()
		if err != nil || got != set {
			t.Errorf("settings() for %v = %+v, %v; want %+v", d, got, err, set)
		}
		if f.Dirty() {
			t.Errorf("form hydrated from %v is dirty", d)
		}
	}
}

// TestSameDurationDifferentSpellingIsClean: dirty is about the effective settings, not the
// spelling of the text field, so a save of an equal value writes nothing.
func TestSameDurationDifferentSpellingIsClean(t *testing.T) {
	f := newForm(core.DefaultSettings()) // hydrated as "3m0s"
	f.ContinueWithin = "180s"
	if f.Dirty() {
		t.Error("equal duration spelled differently is dirty")
	}
	ctl := &spyUpdater{}
	applied := 0
	if err := f.save(ctl, func(core.Settings) { applied++ }); err != nil {
		t.Fatalf("save: %v", err)
	}
	if ctl.calls != 0 {
		t.Errorf("UpdateSettings called %d times for an unchanged form", ctl.calls)
	}
	if applied != 0 {
		t.Errorf("applied called %d times for an unchanged form", applied)
	}
}

func TestEditBackIsClean(t *testing.T) {
	f := newForm(core.DefaultSettings())
	f.Effort = "high"
	if !f.Dirty() {
		t.Error("editing a field did not mark the form dirty")
	}
	f.Effort = ""
	if f.Dirty() {
		t.Error("editing a field back to its snapshot value is dirty")
	}
}

func TestSavePartialEdit(t *testing.T) {
	base := core.DefaultSettings()
	base.SpeakReplies = true
	f := newForm(base)
	f.Effort = "max"
	ctl := &spyUpdater{}
	if err := f.save(ctl, func(core.Settings) {}); err != nil {
		t.Fatalf("save: %v", err)
	}
	want := base
	want.Effort = "max"
	if ctl.got != want {
		t.Errorf("UpdateSettings got %+v, want %+v", ctl.got, want)
	}
}

// TestApprovalModesHydrateAndRebase pins all four approval modes as distinct values. An
// untouched draft follows an external change, a deliberate Yolo edit survives it, Reset
// restores the rebased snapshot, and none of this touches takeover detection.
func TestApprovalModesHydrateAndRebase(t *testing.T) {
	modes := []core.ApprovalMode{
		core.ApproveConsequential,
		core.ApproveEverything,
		core.ApproveNothing,
		core.ApproveYolo,
	}
	for _, mode := range modes {
		set := core.DefaultSettings()
		set.Approvals = mode
		f := newForm(set)
		if f.Approvals != mode || f.Dirty() {
			t.Errorf("hydrate %q: Approvals %q dirty %v", mode, f.Approvals, f.Dirty())
		}
		got, err := f.settings()
		if err != nil || got.Approvals != mode {
			t.Errorf("settings() for %q = %+v, %v", mode, got, err)
		}
	}

	old := core.DefaultSettings()
	old.Approvals = core.ApproveConsequential
	f := newForm(old)
	fresh := old
	fresh.Approvals = core.ApproveYolo
	f.rebase(fresh)
	if f.Approvals != core.ApproveYolo || !f.NeedTakeover {
		t.Errorf("untouched rebase: Approvals %q takeover %v, want yolo and true", f.Approvals, f.NeedTakeover)
	}

	f = newForm(old)
	f.Approvals = core.ApproveYolo
	fresh.Approvals = core.ApproveNothing
	f.rebase(fresh)
	if f.Approvals != core.ApproveYolo || !f.NeedTakeover {
		t.Errorf("edited rebase: Approvals %q takeover %v, want yolo and true", f.Approvals, f.NeedTakeover)
	}
	f.Reset()
	if f.Approvals != core.ApproveNothing || !f.NeedTakeover || f.Dirty() {
		t.Errorf("after Reset: Approvals %q takeover %v dirty %v, want the rebased nothing baseline", f.Approvals, f.NeedTakeover, f.Dirty())
	}
}

// TestYoloSaveWrites proves choosing Yolo stays local until Save, then writes exactly that
// mode once without changing takeover detection.
func TestYoloSaveWrites(t *testing.T) {
	f := newForm(core.DefaultSettings())
	ctl := &spyUpdater{}
	f.Approvals = core.ApproveYolo
	if ctl.calls != 0 {
		t.Fatalf("editing the draft wrote %d times before Save", ctl.calls)
	}
	applied := 0
	if err := f.save(ctl, func(core.Settings) { applied++ }); err != nil {
		t.Fatalf("yolo save: %v", err)
	}
	if ctl.calls != 1 || ctl.got.Approvals != core.ApproveYolo {
		t.Fatalf("yolo save wrote %d times with approvals %q", ctl.calls, ctl.got.Approvals)
	}
	if !ctl.got.NeedTakeover {
		t.Error("yolo save changed takeover detection off")
	}
	if applied != 1 || f.Dirty() {
		t.Errorf("after yolo save: applied %d dirty %v", applied, f.Dirty())
	}
}

// TestSaveAllFieldsPreservesReserved edits everything the form owns and proves the reserved
// SpeakReplies — and anything else outside the editable set — survives the write.
func TestSaveAllFieldsPreservesReserved(t *testing.T) {
	set := core.DefaultSettings()
	set.SpeakReplies = true
	f := newForm(set)

	f.Model = "claude-opus-4-7"
	f.Effort = "low"
	f.Approvals = core.ApproveNothing
	f.NeedTakeover = false
	f.ContinueWithin = "45s"
	f.Language = "en-US"
	f.ShowOverlay = false
	f.HUDEdge = "bottom"

	ctl := &spyUpdater{}
	var appliedGot core.Settings
	applied := 0
	if err := f.save(ctl, func(s core.Settings) { applied++; appliedGot = s }); err != nil {
		t.Fatalf("save: %v", err)
	}
	if ctl.calls != 1 {
		t.Fatalf("UpdateSettings called %d times, want 1", ctl.calls)
	}
	want := core.Settings{
		Model:          "claude-opus-4-7",
		Effort:         "low",
		Approvals:      core.ApproveNothing,
		NeedTakeover:   false,
		ContinueWithin: 45 * time.Second,
		Language:       "en-US",
		ShowOverlay:    false,
		HUDEdge:        "bottom",
		SpeakReplies:   true,
	}
	if ctl.got != want {
		t.Errorf("UpdateSettings got %+v, want %+v", ctl.got, want)
	}
	if applied != 1 {
		t.Fatalf("applied called %d times, want 1", applied)
	}
	if appliedGot != ctl.got {
		t.Errorf("applied got %+v, want %+v", appliedGot, ctl.got)
	}
	if f.Dirty() {
		t.Error("form still dirty after a successful save")
	}
}

// TestSaveUnchangedWritesNothing covers hydration too: a freshly hydrated form — here from a
// fully populated snapshot — is clean, and saving it never reaches the controller.
func TestSaveUnchangedWritesNothing(t *testing.T) {
	f := newForm(core.Settings{
		Model:          "claude-opus-4-7",
		Effort:         "high",
		Approvals:      core.ApproveEverything,
		NeedTakeover:   false,
		ContinueWithin: 90 * time.Second,
		Language:       "pt-BR",
		ShowOverlay:    false,
		HUDEdge:        "bottom",
		SpeakReplies:   true,
	})
	if f.Dirty() {
		t.Error("hydrated form is dirty")
	}
	ctl := &spyUpdater{}
	applied := 0
	if err := f.save(ctl, func(core.Settings) { applied++ }); err != nil {
		t.Fatalf("save: %v", err)
	}
	if ctl.calls != 0 || applied != 0 {
		t.Errorf("unchanged save: UpdateSettings %d calls, applied %d calls; want 0, 0", ctl.calls, applied)
	}
}

// TestSaveInvalidDurationKeepsDraft: an unparseable duration never reaches the controller and
// the user's text survives for fixing.
func TestSaveInvalidDurationKeepsDraft(t *testing.T) {
	for _, text := range []string{"soon", "3", "3 minutes"} {
		f := newForm(core.DefaultSettings())
		f.ContinueWithin = text
		ctl := &spyUpdater{}
		applied := 0
		if err := f.save(ctl, func(core.Settings) { applied++ }); err == nil {
			t.Fatalf("save with duration %q returned nil error", text)
		}
		if ctl.calls != 0 {
			t.Errorf("UpdateSettings called %d times for an invalid form", ctl.calls)
		}
		if applied != 0 {
			t.Errorf("applied called %d times for a failed save", applied)
		}
		if f.ContinueWithin != text {
			t.Errorf("ContinueWithin = %q, want draft %q preserved", f.ContinueWithin, text)
		}
		if !f.Dirty() {
			t.Error("form not dirty after a failed save")
		}
	}
}

// TestSaveInvalidDomainKeepsDraft: domain rules belong to config.Validate — the form passes
// its error through and writes nothing. A negative duration parses fine and is rejected here,
// which also proves parse-then-validate order.
func TestSaveInvalidDomainKeepsDraft(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Form)
	}{
		{"effort", func(f *Form) { f.Effort = "ludicrous" }},
		{"approvals", func(f *Form) { f.Approvals = "sometimes" }},
		{"hud edge", func(f *Form) { f.HUDEdge = "left" }},
		{"model with space", func(f *Form) { f.Model = "two words" }},
		{"negative duration", func(f *Form) { f.ContinueWithin = "-5s" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newForm(core.DefaultSettings())
			tc.mutate(f)
			ctl := &spyUpdater{}
			err := f.save(ctl, func(core.Settings) {})
			if err == nil {
				t.Fatal("save with an invalid field returned nil error")
			}
			if !strings.Contains(err.Error(), "config:") {
				t.Errorf("save error %q does not come from config.Validate", err)
			}
			if ctl.calls != 0 {
				t.Errorf("UpdateSettings called %d times for an invalid form", ctl.calls)
			}
			if !f.Dirty() {
				t.Error("form not dirty after a failed save")
			}
		})
	}
}

// TestSaveUpdateErrorRetry: a controller failure keeps the draft and dirty flag, and a later
// save retries the whole write and applies exactly once.
func TestSaveUpdateErrorRetry(t *testing.T) {
	f := newForm(core.DefaultSettings())
	f.Model = "claude-sonnet-4-7"

	errBoom := errors.New("settings store is read-only")
	ctl := &spyUpdater{err: errBoom}
	applied := 0
	if err := f.save(ctl, func(core.Settings) { applied++ }); !errors.Is(err, errBoom) {
		t.Fatalf("save error = %v, want %v", err, errBoom)
	}
	if applied != 0 {
		t.Errorf("applied called %d times for a failed save", applied)
	}
	if f.Model != "claude-sonnet-4-7" {
		t.Errorf("Model = %q, want draft preserved", f.Model)
	}
	if !f.Dirty() {
		t.Error("form not dirty after a failed save")
	}

	ctl.err = nil
	if err := f.save(ctl, func(core.Settings) { applied++ }); err != nil {
		t.Fatalf("retry save: %v", err)
	}
	if applied != 1 {
		t.Errorf("applied called %d times, want 1", applied)
	}
	if ctl.got.Model != "claude-sonnet-4-7" {
		t.Errorf("UpdateSettings got model %q, want %q", ctl.got.Model, "claude-sonnet-4-7")
	}
	if f.Dirty() {
		t.Error("form still dirty after a successful retry")
	}
}

func TestResetRestoresDraft(t *testing.T) {
	base := core.DefaultSettings()
	f := newForm(base)
	f.Model = "x"
	f.Effort = "max"
	f.ContinueWithin = "90s"
	f.HUDEdge = "bottom"
	if !f.Dirty() {
		t.Fatal("edits did not mark the form dirty")
	}
	f.Reset()
	checkDraft(t, f, base)
	if f.Dirty() {
		t.Error("form dirty after Reset")
	}
	ctl := &spyUpdater{}
	if err := f.save(ctl, func(core.Settings) {}); err != nil {
		t.Fatalf("save after Reset: %v", err)
	}
	if ctl.calls != 0 {
		t.Errorf("UpdateSettings called %d times after Reset", ctl.calls)
	}
}

// TestAgentEmptyMeansClaudeCleanly: the empty setting hydrates as Claude without dirtying,
// and saving that untouched hydrated form writes nothing and keeps the snapshot spelling.
func TestAgentEmptyMeansClaudeCleanly(t *testing.T) {
	f := newForm(core.DefaultSettings())
	if f.Agent != core.AgentClaude {
		t.Fatalf("Agent = %q, want claude", f.Agent)
	}
	if f.Dirty() {
		t.Fatal("hydrated default-agent form is dirty")
	}
	got, err := f.settings()
	if err != nil {
		t.Fatal(err)
	}
	if got != core.DefaultSettings() || got.Agent != "" {
		t.Errorf("settings() = %+v, want the unchanged snapshot with Agent empty", got)
	}
	ctl := &spyUpdater{}
	if err := f.save(ctl, nil); err != nil {
		t.Fatal(err)
	}
	if ctl.calls != 0 {
		t.Errorf("UpdateSettings called %d times for a hydrated default form", ctl.calls)
	}
}

// TestAgentSameSelectionDoesNotClearModel: picking Claude when the snapshot already means
// Claude (empty or explicit) is not a switch and keeps the model draft.
func TestAgentSameSelectionDoesNotClearModel(t *testing.T) {
	for _, baseAgent := range []core.AgentKind{"", core.AgentClaude} {
		set := core.DefaultSettings()
		set.Agent = baseAgent
		set.Model = "claude-opus-4-7"
		f := newForm(set)
		f.SetAgent(core.AgentClaude)
		f.SetAgent("")
		if f.Model != "claude-opus-4-7" {
			t.Errorf("base agent %q: model cleared to %q by a no-op agent pick", baseAgent, f.Model)
		}
		if f.Dirty() {
			t.Errorf("base agent %q: no-op agent pick dirtied the form", baseAgent)
		}
	}
}

// TestAgentSwitchClearsModel: a real switch drops the old agent's model; selecting a model
// afterwards keeps its ID exactly and survives reset, save and failed save.
func TestAgentSwitchClearsModel(t *testing.T) {
	set := core.DefaultSettings()
	set.Model = "claude-opus-4-7"
	f := newForm(set)
	f.SetAgent(core.AgentOpenCode)
	if f.Agent != core.AgentOpenCode || f.Model != "" {
		t.Fatalf("after switch: Agent %q Model %q, want opencode and empty", f.Agent, f.Model)
	}
	if !f.Dirty() {
		t.Fatal("agent switch did not dirty the form")
	}
	const providerModel = "kimi-code-plan-global/k3.1-pro"
	f.SetModel(providerModel)

	// A failed save keeps both drafts.
	ctl := &spyUpdater{err: errors.New("refused")}
	if err := f.save(ctl, nil); err == nil {
		t.Fatal("failed save returned nil")
	}
	if f.Agent != core.AgentOpenCode || f.Model != providerModel {
		t.Errorf("failed save lost drafts: Agent %q Model %q", f.Agent, f.Model)
	}
	// Reset restores the snapshot's agent and model together.
	f.Reset()
	if f.Agent != core.AgentClaude || f.Model != "claude-opus-4-7" || f.Dirty() {
		t.Errorf("after Reset: Agent %q Model %q dirty %v", f.Agent, f.Model, f.Dirty())
	}
	// A successful save writes the switch and the exact provider/model.
	f.SetAgent(core.AgentOpenCode)
	f.SetModel(providerModel)
	ctl.err = nil
	if err := f.save(ctl, nil); err != nil {
		t.Fatal(err)
	}
	if ctl.got.Agent != core.AgentOpenCode || ctl.got.Model != providerModel {
		t.Errorf("saved Agent %q Model %q, want opencode and %q", ctl.got.Agent, ctl.got.Model, providerModel)
	}
	if f.Dirty() {
		t.Error("form dirty after successful agent switch save")
	}
}

// TestAgentAndModelCoupledRebase: the selection (Agent, Model) follows/protects together.
func TestAgentAndModelCoupledRebase(t *testing.T) {
	// Untouched selection follows the fresh snapshot while another edited field survives.
	old := core.DefaultSettings()
	old.Agent = core.AgentClaude
	old.Model = "claude-opus-4-7"
	f := newForm(old)
	f.Effort = "max"
	fresh := old
	fresh.Agent = core.AgentCodex
	fresh.Model = "gpt-6.3-astra"
	f.rebase(fresh)
	if f.Agent != core.AgentCodex || f.Model != "gpt-6.3-astra" {
		t.Errorf("untouched selection: Agent %q Model %q, want codex/gpt-6.3-astra", f.Agent, f.Model)
	}
	if f.Effort != "max" {
		t.Errorf("edited Effort = %q, want max preserved", f.Effort)
	}

	// Edited Model keeps the old agent too: a model never pairs with the fresh agent.
	f = newForm(old)
	f.SetModel("claude-sonnet-4-7")
	f.rebase(fresh)
	if f.Agent != core.AgentClaude || f.Model != "claude-sonnet-4-7" {
		t.Errorf("edited model: Agent %q Model %q, want claude/sonnet preserved together", f.Agent, f.Model)
	}

	// Edited Agent (model cleared) keeps the draft selection even when fresh matches agent.
	f = newForm(old)
	f.SetAgent(core.AgentCodex)
	f.rebase(fresh)
	if f.Agent != core.AgentCodex || f.Model != "" {
		t.Errorf("edited agent: Agent %q Model %q, want codex/empty draft preserved", f.Agent, f.Model)
	}
}

// TestEffortSupported: only Claude Code and Codex expose effort.
func TestEffortSupported(t *testing.T) {
	for _, tc := range []struct {
		agent core.AgentKind
		want  bool
	}{
		{core.AgentClaude, true},
		{"", true},
		{core.AgentCodex, true},
		{core.AgentOpenCode, false},
		{core.AgentKind("other"), false},
	} {
		if got := EffortSupported(tc.agent); got != tc.want {
			t.Errorf("EffortSupported(%q) = %v, want %v", tc.agent, got, tc.want)
		}
	}
}
