package settings

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// stubCtl is the demo controller with counted settings calls, a failure switch for
// UpdateSettings and a settable Health. Used from one goroutine (the test's, or the GTK
// thread in the live test), so it needs no lock of its own.
type stubCtl struct {
	*fake.Controller
	fail     error
	updates  int
	reads    int
	statuses int
	rechecks int
	health   core.Health
}

func newStub(t *testing.T, set core.Settings) *stubCtl {
	t.Helper()
	c := &stubCtl{Controller: fake.New()}
	if err := c.Controller.UpdateSettings(set); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *stubCtl) UpdateSettings(s core.Settings) error {
	c.updates++
	if c.fail != nil {
		return c.fail
	}
	return c.Controller.UpdateSettings(s)
}

func (c *stubCtl) Settings() core.Settings {
	c.reads++
	return c.Controller.Settings()
}

func (c *stubCtl) Status() core.Status {
	c.statuses++
	st := c.Controller.Status()
	st.Health = c.health
	return st
}

func (c *stubCtl) Recheck() { c.rechecks++ }

// seeded is a fully populated snapshot that differs from the defaults in every field the
// form edits, with the reserved SpeakReplies set.
func seeded() core.Settings {
	return core.Settings{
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
}

// appliedLog records the applied callback.
type appliedLog struct{ got []core.Settings }

func (a *appliedLog) fn(s core.Settings) { a.got = append(a.got, s) }

func TestOpenHydratesWithoutWriting(t *testing.T) {
	ctl := newStub(t, seeded())
	ctl.health = core.Health{Hex: "Hex isn't running"}
	var log appliedLog
	s := &state{ctl: ctl, applied: log.fn}
	if !s.open() {
		t.Fatal("open of a fresh page reported closed")
	}
	checkDraft(t, s.form, seeded())
	if s.dirty() {
		t.Error("hydrated page is dirty")
	}
	if s.hex != "Hex isn't running" {
		t.Errorf("hex = %q, want the Health.Hex text", s.hex)
	}
	s.save() // a clean save is a no-op
	s.open()
	s.open()
	if ctl.updates != 0 || len(log.got) != 0 {
		t.Errorf("load wrote: %d updates, %d applied", ctl.updates, len(log.got))
	}
	if s.saved {
		t.Error("a clean save reported Applied")
	}
	if ctl.statuses != 1 {
		t.Errorf("Status read %d times over three opens, want once", ctl.statuses)
	}
	if ctl.reads != 3 {
		t.Errorf("Settings read %d times over three opens, want 3", ctl.reads)
	}
}

// TestReopenRebasesDrafts: settings changed elsewhere reach the untouched fields, edited
// drafts (including an unparseable duration) and the last error survive.
func TestReopenRebasesDrafts(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.form.Effort = "max"
	s.form.ContinueWithin = "soon"
	s.save()
	if s.failed == "" {
		t.Fatal("unparseable duration saved without error")
	}
	failed := s.failed

	elsewhere := core.DefaultSettings()
	elsewhere.Model = "claude-sonnet-4-7"
	elsewhere.Effort = "low"
	elsewhere.HUDEdge = "bottom"
	elsewhere.ContinueWithin = time.Minute
	elsewhere.SpeakReplies = true
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	s.open()

	if s.form.Effort != "max" || s.form.ContinueWithin != "soon" {
		t.Errorf("drafts lost on reopen: effort %q, follow-up %q", s.form.Effort, s.form.ContinueWithin)
	}
	if s.form.Model != "claude-sonnet-4-7" || s.form.HUDEdge != "bottom" {
		t.Errorf("untouched fields did not follow the snapshot: model %q, edge %q", s.form.Model, s.form.HUDEdge)
	}
	if s.failed != failed {
		t.Errorf("error after reopen = %q, want %q kept", s.failed, failed)
	}
	if ctl.updates != 0 {
		t.Errorf("reopen wrote %d times", ctl.updates)
	}

	s.form.ContinueWithin = "45s"
	s.save()
	want := elsewhere
	want.Effort = "max"
	want.ContinueWithin = 45 * time.Second
	if got := ctl.Controller.Settings(); got != want {
		t.Errorf("saved %+v, want %+v (SpeakReplies from the fresh snapshot)", got, want)
	}
}

// TestRebaseCleanFollowsSnapshot: a clean form, even one with a duration spelled
// differently, takes every fresh value.
func TestRebaseCleanFollowsSnapshot(t *testing.T) {
	f := newForm(core.DefaultSettings())
	f.ContinueWithin = "180s"
	f.rebase(seeded())
	checkDraft(t, f, seeded())
	if f.Dirty() {
		t.Error("rebased clean form is dirty")
	}
}

// TestFailedSaveThenRetry: an invalid field is refused by validation before the controller,
// a controller refusal keeps everything, and the retry writes and applies exactly once.
func TestFailedSaveThenRetry(t *testing.T) {
	base := core.DefaultSettings()
	base.SpeakReplies = true
	ctl := newStub(t, base)
	var log appliedLog
	s := &state{ctl: ctl, applied: log.fn}
	s.open()

	s.form.Model = "two words"
	s.form.HUDEdge = "bottom"
	s.save()
	if !strings.Contains(s.failed, "config:") {
		t.Errorf("invalid model error = %q, want config.Validate's", s.failed)
	}
	if ctl.updates != 0 {
		t.Errorf("invalid form reached UpdateSettings %d times", ctl.updates)
	}

	s.form.Model = "claude-opus-4-7"
	ctl.fail = errors.New("settings are locked")
	s.save()
	if s.failed != "settings are locked" || s.saved {
		t.Errorf("after a refused write: failed %q saved %v", s.failed, s.saved)
	}
	if ctl.updates != 1 || len(log.got) != 0 {
		t.Errorf("refused write: %d updates, %d applied; want 1, 0", ctl.updates, len(log.got))
	}
	if !s.dirty() || s.form.Model != "claude-opus-4-7" || s.form.HUDEdge != "bottom" {
		t.Error("drafts lost after a refused write")
	}
	s.open() // a reopen in between keeps drafts and error
	if s.failed != "settings are locked" || s.form.HUDEdge != "bottom" {
		t.Errorf("reopen dropped the failure: failed %q edge %q", s.failed, s.form.HUDEdge)
	}

	ctl.fail = nil
	s.save()
	want := base
	want.Model = "claude-opus-4-7"
	want.HUDEdge = "bottom"
	if ctl.updates != 2 || len(log.got) != 1 || log.got[0] != want {
		t.Fatalf("retry: %d updates, applied %+v; want 2 and [%+v]", ctl.updates, log.got, want)
	}
	if s.failed != "" || !s.saved || s.dirty() {
		t.Errorf("after retry: failed %q saved %v dirty %v", s.failed, s.saved, s.dirty())
	}
	s.save()
	if ctl.updates != 2 || len(log.got) != 1 {
		t.Error("a second save of the same settings wrote again")
	}
	s.edited()
	if s.saved {
		t.Error("an edit kept Applied")
	}
}

// TestSaveAgentSwitchRechecksOnce: a successful save that changes the effective agent starts
// one health recheck, because Setup may never be built. Refused, unchanged and same-agent
// saves never do.
func TestSaveAgentSwitchRechecksOnce(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.save() // unchanged
	if ctl.rechecks != 0 {
		t.Fatalf("unchanged save started %d rechecks", ctl.rechecks)
	}

	if !s.setAgent(core.AgentCodex) {
		t.Fatal("agent switch reported no change")
	}
	ctl.fail = errors.New("settings are locked")
	s.save()
	if s.failed == "" || ctl.rechecks != 0 {
		t.Fatalf("refused save: failed %q rechecks %d", s.failed, ctl.rechecks)
	}
	ctl.fail = nil
	s.save()
	if s.failed != "" || !s.saved {
		t.Fatalf("agent switch save: failed %q saved %v", s.failed, s.saved)
	}
	if ctl.rechecks != 1 {
		t.Fatalf("agent switch started %d rechecks, want 1", ctl.rechecks)
	}

	s.save() // now unchanged
	if ctl.rechecks != 1 {
		t.Errorf("unchanged save started another recheck: %d", ctl.rechecks)
	}
	s.form.Effort = "low"
	s.edited()
	s.save()
	if s.failed != "" || ctl.rechecks != 1 {
		t.Errorf("same-agent save: failed %q rechecks %d, want no recheck", s.failed, ctl.rechecks)
	}
	if !s.setAgent(core.AgentClaude) {
		t.Fatal("switch back reported no change")
	}
	s.save()
	if ctl.rechecks != 2 {
		t.Errorf("second agent switch started %d total rechecks, want 2", ctl.rechecks)
	}
}

// TestCleanDropsStaleFailure: once the drafts are back to the saved settings — edited
// back, or met by a rebase — the refusal goes, since Save and Discard are off.
func TestCleanDropsStaleFailure(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.form.Model = "two words"
	s.save()
	if s.failed == "" {
		t.Fatal("invalid model saved")
	}
	s.form.Model = "still bad"
	s.edited()
	if s.failed == "" {
		t.Error("an edit that is still dirty dropped the refusal")
	}
	s.form.Model = ""
	s.edited()
	if s.failed != "" || s.dirty() {
		t.Errorf("edited back to the snapshot: failed %q dirty %v", s.failed, s.dirty())
	}

	s.form.HUDEdge = "bottom"
	ctl.fail = errors.New("settings are locked")
	s.save()
	if s.failed == "" {
		t.Fatal("refused write left no failure")
	}
	ctl.fail = nil
	s.open() // the snapshot has not moved: still dirty, refusal kept
	if s.failed == "" {
		t.Error("a reopen of a dirty form dropped the refusal")
	}
	elsewhere := core.DefaultSettings()
	elsewhere.HUDEdge = "bottom"
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	s.open()
	if s.failed != "" || s.dirty() {
		t.Errorf("rebased onto the draft: failed %q dirty %v", s.failed, s.dirty())
	}
}

// TestOutOfOrderEditsSaveTheSame: the saved settings depend on the final drafts, not on
// the order they were edited in.
func TestOutOfOrderEditsSaveTheSame(t *testing.T) {
	edits := []func(*Form){
		func(f *Form) { f.Effort = "low" },
		func(f *Form) { f.HUDEdge = "bottom" },
		func(f *Form) { f.ShowOverlay = false },
		func(f *Form) { f.ContinueWithin = "1m" },
		func(f *Form) { f.Effort = "medium" }, // later edit of the same field wins
	}
	run := func(order []int) core.Settings {
		ctl := newStub(t, core.DefaultSettings())
		s := &state{ctl: ctl}
		s.open()
		for _, i := range order {
			edits[i](s.form)
		}
		s.save()
		if ctl.updates != 1 {
			t.Fatalf("order %v: %d writes, want 1", order, ctl.updates)
		}
		return ctl.Controller.Settings()
	}
	a := run([]int{0, 1, 2, 3, 4})
	b := run([]int{3, 2, 0, 1, 4})
	if a != b || a.Effort != "medium" {
		t.Errorf("orders saved %+v and %+v", a, b)
	}
}

func TestDiscard(t *testing.T) {
	ctl := newStub(t, seeded())
	s := &state{ctl: ctl}
	s.open()
	s.form.Model = "two words"
	s.save()
	s.discard()
	checkDraft(t, s.form, seeded())
	if s.failed != "" || s.dirty() || ctl.updates != 0 {
		t.Errorf("discard: failed %q dirty %v updates %d", s.failed, s.dirty(), ctl.updates)
	}
}

// TestNoticeIsIndependent: any notice text is shown as it came, apart from save feedback,
// and only Dismiss hides it.
func TestNoticeIsIndependent(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.form.Model = "two words"
	s.save()
	failed := s.failed

	text := "Couldn't save your settings, so they last only until fazai restarts: disk full"
	if !s.apply(core.Event{Kind: core.EvNotice, Text: text}) || s.notice != text {
		t.Fatalf("notice = %q, want it shown literally", s.notice)
	}
	if s.failed != failed || !s.dirty() {
		t.Error("a notice touched the save failure or the drafts")
	}
	other := "Takeover detection is off"
	s.apply(core.Event{Kind: core.EvNotice, Text: other})
	if s.notice != other {
		t.Errorf("notice = %q, want the latest", s.notice)
	}
	if s.apply(core.Event{Kind: core.EvNotice}) || s.notice != other {
		t.Error("an empty notice replaced the shown one")
	}
	s.form.Model = "ok"
	s.save()
	if s.notice != other {
		t.Error("a successful save hid the notice")
	}
	s.dismiss()
	if s.notice != "" {
		t.Error("dismiss kept the notice")
	}
	for _, k := range []core.EventKind{core.EvLevel, core.EvPartial, core.EvAssistantDelta, core.EvState} {
		if s.apply(core.Event{Kind: k, Text: "x"}) {
			t.Errorf("%s changed the page", k)
		}
	}
}

func TestHealthHint(t *testing.T) {
	s := &state{ctl: newStub(t, core.DefaultSettings())}
	s.open()
	if s.apply(core.Event{Kind: core.EvHealth}) {
		t.Error("EvHealth without Health changed the page")
	}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{Hex: "Hex isn't running"}}) || s.hex != "Hex isn't running" {
		t.Errorf("hex = %q", s.hex)
	}
	if !s.apply(core.Event{Kind: core.EvHealth, Health: &core.Health{}}) || s.hex != "" {
		t.Errorf("hex = %q after Hex recovered", s.hex)
	}
}

func TestCloseIsPermanent(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	var log appliedLog
	s := &state{ctl: ctl, applied: log.fn}
	s.open()
	s.form.Effort = "max"
	s.close()
	s.save()
	s.discard()
	if s.open() {
		t.Error("open after close reported usable")
	}
	if s.apply(core.Event{Kind: core.EvNotice, Text: "late"}) {
		t.Error("apply after close changed the page")
	}
	if s.dirty() || ctl.updates != 0 || len(log.got) != 0 || ctl.reads != 1 {
		t.Errorf("after close: dirty %v updates %d applied %d reads %d", s.dirty(), ctl.updates, len(log.got), ctl.reads)
	}
}

// TestSettingsCopy keeps the page's copy within the design rules.
func TestSettingsCopy(t *testing.T) {
	keys := []copybook.Key{
		copybook.SettingsTitle, copybook.SettingsSave, copybook.SettingsDiscard, copybook.SettingsApplied,
		copybook.SettingsEffort, copybook.SettingsEffortHint,
		copybook.SettingsEffortDefault, copybook.SettingsEffortLow, copybook.SettingsEffortMedium,
		copybook.SettingsEffortHigh, copybook.SettingsEffortXHigh, copybook.SettingsEffortMax,
		copybook.SettingsGroupApprovals, copybook.SettingsApprovals, copybook.SettingsApprovalsHint,
		copybook.SettingsApproveImportant, copybook.SettingsApproveEvery, copybook.SettingsApproveCommands,
		copybook.SettingsApproveYolo, copybook.SettingsYoloWarning,
		copybook.SettingsTakeover, copybook.SettingsTakeoverHint, copybook.SettingsGroupDictation,
		copybook.SettingsLanguage, copybook.SettingsLanguageHint, copybook.SettingsLanguagePlaceholder,
		copybook.SettingsFollowUp, copybook.SettingsFollowUpHint, copybook.SettingsGroupScreen,
		copybook.SettingsOverlay, copybook.SettingsOverlayHint, copybook.SettingsHUDEdge,
		copybook.SettingsHUDEdgeHint, copybook.SettingsEdgeTop, copybook.SettingsEdgeBottom,
		copybook.SettingsSetupLink, copybook.SettingsSetupLinkHint, copybook.SettingsDismiss,
	}
	for _, k := range keys {
		s := copybook.Text(k)
		if s == "" || strings.Contains(s, "!") || strings.Contains(s, "...") {
			t.Errorf("copy %q breaks the rules (empty, exclamation or three dots)", s)
		}
	}
	if got := copybook.Text(copybook.SettingsApproveCommands); got != "Commands only" {
		t.Errorf("commands-only approval choice %q, want Commands only", got)
	}
	if got := copybook.Text(copybook.SettingsApprovalsHint); got != "Shell commands always ask first, except in Yolo." {
		t.Errorf("approvals hint %q, want the shell-command rule", got)
	}
	if got := copybook.Text(copybook.SettingsApproveYolo); got != "Yolo" {
		t.Errorf("Yolo approval choice %q, want Yolo", got)
	}
	if got := copybook.Text(copybook.SettingsYoloWarning); got != "Yolo runs every action, even shell commands, without asking." {
		t.Errorf("Yolo warning %q", got)
	}
	// A successful save is only in memory until the store writes it, so the header must not
	// promise more than that.
	if got := copybook.Text(copybook.SettingsApplied); got != "Applied" {
		t.Errorf("save feedback %q, want Applied", got)
	}
	if got := copybook.SettingsSaveFailed("disk full"); got != "Couldn't save your settings. disk full" {
		t.Errorf("SettingsSaveFailed = %q", got)
	}
}

// TestExternalSettingsRebasesUntouchedKeepsEdits: EvSettings with no payload reads current
// Settings, moves untouched fields and the untouched agent/model selection, keeps real unsaved
// edits, writes nothing, clears Applied and drops a refusal once nothing is left to save.
func TestExternalSettingsRebasesUntouchedKeepsEdits(t *testing.T) {
	base := core.DefaultSettings()
	base.Agent = core.AgentClaude
	base.Model = "claude-opus-4-7"
	base.HUDEdge = "top"
	ctl := newStub(t, base)
	s := &state{ctl: ctl}
	s.open()

	// A distinct initial save becomes the snapshot; fields in it are no longer unsaved edits.
	s.form.HUDEdge = "bottom"
	s.edited()
	s.save()
	if !s.saved || ctl.updates != 1 {
		t.Fatalf("initial save: saved %v updates %d", s.saved, ctl.updates)
	}

	// These are real unsaved edits: they were made after the save and must survive rebase.
	s.form.Effort = "max"
	s.form.Language = "en-US"
	s.edited()

	elsewhere := ctl.Controller.Settings()
	elsewhere.Agent = core.AgentCodex
	elsewhere.Model = "gpt-6.3-astra"
	elsewhere.HUDEdge = "top" // saved below, but not edited since: it follows the fresh value
	elsewhere.ContinueWithin = time.Minute
	elsewhere.SpeakReplies = true
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	reads := ctl.reads
	if !s.apply(core.Event{Kind: core.EvSettings}) {
		t.Fatal("EvSettings reported no change")
	}
	if ctl.reads != reads+1 {
		t.Errorf("EvSettings read Settings %d times, want 1", ctl.reads-reads)
	}
	// Agent and Model were untouched since the last save, so both follow the fresh snapshot.
	if s.form.Agent != core.AgentCodex || s.form.Model != "gpt-6.3-astra" {
		t.Errorf("untouched selection: Agent %q Model %q", s.form.Agent, s.form.Model)
	}
	if s.form.ContinueWithin != "1m0s" {
		t.Errorf("untouched ContinueWithin = %q, want 1m0s", s.form.ContinueWithin)
	}
	if s.form.HUDEdge != "top" {
		t.Errorf("saved-but-untouched HUDEdge = %q, want it to track the fresh settings", s.form.HUDEdge)
	}
	// Unsaved edits survive and Applied clears; no write happens on the event.
	if s.form.Effort != "max" || s.form.Language != "en-US" {
		t.Errorf("unsaved edits lost: Effort %q Language %q", s.form.Effort, s.form.Language)
	}
	if s.saved || ctl.updates != 1 {
		t.Errorf("EvSettings: saved %v updates %d, want false and 1", s.saved, ctl.updates)
	}

	// An external change that brings the settings into line with the edits makes the form
	// clean and drops the stale refusal.
	ctl.fail = errors.New("settings are locked")
	s.save()
	if s.failed == "" {
		t.Fatal("refused save left no failure")
	}
	ctl.fail = nil
	matching := ctl.Controller.Settings()
	matching.Effort = "max"
	matching.Language = "en-US"
	if err := ctl.Controller.UpdateSettings(matching); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if s.failed != "" || s.dirty() {
		t.Errorf("after matching EvSettings: failed %q dirty %v", s.failed, s.dirty())
	}
}

// TestApprovalRebaseStaleFailureAndDiscard pins approval-specific rebase behavior: an
// untouched draft follows an external Yolo change, a deliberate Nothing draft survives an
// external change, a refusal goes away when the draft becomes stale, a refused Yolo save
// leaves live approvals alone, and Discard drops that draft without writing. Takeover
// detection is never an approval side effect.
func TestApprovalRebaseStaleFailureAndDiscard(t *testing.T) {
	base := core.DefaultSettings()
	ctl := newStub(t, base)
	s := &state{ctl: ctl}
	s.open()

	external := base
	external.Approvals = core.ApproveYolo
	if err := ctl.Controller.UpdateSettings(external); err != nil {
		t.Fatal(err)
	}
	if !s.apply(core.Event{Kind: core.EvSettings}) {
		t.Fatal("external Yolo EvSettings reported no change")
	}
	if s.form.Approvals != core.ApproveYolo || s.dirty() {
		t.Errorf("untouched approval after rebase %q dirty %v, want clean yolo", s.form.Approvals, s.dirty())
	}
	if !s.form.NeedTakeover || !ctl.Controller.Settings().NeedTakeover {
		t.Error("external Yolo changed takeover detection")
	}

	s.form.Approvals = core.ApproveNothing
	s.edited()
	external.Approvals = core.ApproveConsequential
	if err := ctl.Controller.UpdateSettings(external); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if s.form.Approvals != core.ApproveNothing || !s.dirty() {
		t.Errorf("deliberate Nothing draft %q dirty %v, want preserved dirty draft", s.form.Approvals, s.dirty())
	}

	ctl.fail = errors.New("settings are locked")
	s.save()
	if s.failed != "settings are locked" || !s.dirty() || s.form.Approvals != core.ApproveNothing {
		t.Errorf("refused Nothing save: failed %q dirty %v approvals %q", s.failed, s.dirty(), s.form.Approvals)
	}
	ctl.fail = nil
	matching := ctl.Controller.Settings()
	matching.Approvals = core.ApproveNothing
	if err := ctl.Controller.UpdateSettings(matching); err != nil {
		t.Fatal(err)
	}
	s.apply(core.Event{Kind: core.EvSettings})
	if s.failed != "" || s.dirty() {
		t.Errorf("stale Nothing draft after matching EvSettings: failed %q dirty %v", s.failed, s.dirty())
	}

	updates := ctl.updates
	s.form.Approvals = core.ApproveYolo
	s.edited()
	if got := ctl.Controller.Settings().Approvals; got != core.ApproveNothing {
		t.Fatalf("Yolo draft changed live approvals to %q before Save", got)
	}
	ctl.fail = errors.New("settings are locked")
	s.save()
	if s.failed != "settings are locked" || !s.dirty() || s.form.Approvals != core.ApproveYolo {
		t.Errorf("refused Yolo save: failed %q dirty %v approvals %q", s.failed, s.dirty(), s.form.Approvals)
	}
	if ctl.updates != updates+1 {
		t.Errorf("refused Yolo save reached UpdateSettings %d times, want %d", ctl.updates, updates+1)
	}
	if got := ctl.Controller.Settings().Approvals; got != core.ApproveNothing {
		t.Errorf("refused Yolo save changed live approvals to %q", got)
	}
	ctl.fail = nil
	s.discard()
	if s.form.Approvals != core.ApproveNothing || s.dirty() || s.failed != "" {
		t.Errorf("after Discard: approvals %q dirty %v failed %q", s.form.Approvals, s.dirty(), s.failed)
	}
	if ctl.updates != updates+1 || ctl.Controller.Settings().Approvals != core.ApproveNothing {
		t.Errorf("Discard wrote or changed approvals: updates %d live %q", ctl.updates, ctl.Controller.Settings().Approvals)
	}
	if !s.form.NeedTakeover || !ctl.Controller.Settings().NeedTakeover {
		t.Error("approval drafts changed takeover detection")
	}
}

// TestEvSettingsOwnSaveEchoPreservesApplied: the controller publishes EvSettings for the
// page's own successful save too. That echo carries no new settings, so it neither clears
// Applied nor causes a redraw.
func TestEvSettingsOwnSaveEchoPreservesApplied(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.form.HUDEdge = "bottom"
	s.edited()
	s.save()
	if !s.saved {
		t.Fatal("setup save did not report Applied")
	}
	reads := ctl.reads
	if s.apply(core.Event{Kind: core.EvSettings}) {
		t.Error("own-save EvSettings echo reported a visible change")
	}
	if ctl.reads != reads+1 {
		t.Errorf("EvSettings read Settings %d times, want 1", ctl.reads-reads)
	}
	if !s.saved || s.dirty() || s.failed != "" {
		t.Errorf("after own-save echo: saved %v dirty %v failed %q", s.saved, s.dirty(), s.failed)
	}
}

// TestEvSettingsUnchangedNotificationIgnored: a payload-less notification whose settings are
// exactly the ones the form already knows is noise, even while drafts or a refusal are shown.
func TestEvSettingsUnchangedNotificationIgnored(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.form.Model = "two words"
	s.edited()
	s.save()
	if s.failed == "" {
		t.Fatal("setup: invalid model save left no failure")
	}
	failed := s.failed
	reads := ctl.reads
	if s.apply(core.Event{Kind: core.EvSettings}) {
		t.Error("unchanged EvSettings reported a visible change")
	}
	if ctl.reads != reads+1 {
		t.Errorf("unchanged EvSettings read Settings %d times, want 1", ctl.reads-reads)
	}
	if s.failed != failed || !s.dirty() {
		t.Errorf("unchanged EvSettings disturbed drafts: failed %q dirty %v", s.failed, s.dirty())
	}
}

// TestEvSettingsDefaultAgentSpellingIgnored: the empty setting and explicit claude are the
// same effective agent, so rewriting only that spelling is another unchanged notification.
func TestEvSettingsDefaultAgentSpellingIgnored(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.form.HUDEdge = "bottom"
	s.edited()
	s.save()
	if !s.saved {
		t.Fatal("setup save did not report Applied")
	}
	explicit := ctl.Controller.Settings()
	explicit.Agent = core.AgentClaude
	if err := ctl.Controller.UpdateSettings(explicit); err != nil {
		t.Fatal(err)
	}
	if s.apply(core.Event{Kind: core.EvSettings}) {
		t.Error("default-agent respelling reported a visible change")
	}
	if !s.saved {
		t.Error("default-agent respelling cleared Applied")
	}
}

// TestSaveRebasesUntouchedBeforeWrite: save pulls the current snapshot first, so an
// external change whose EvSettings was missed still moves untouched fields, while the
// user's deliberate edits (including the coupled agent/model selection) win.
func TestSaveRebasesUntouchedBeforeWrite(t *testing.T) {
	base := core.DefaultSettings()
	base.Agent = core.AgentClaude
	base.Model = "claude-opus-4-7"
	base.HUDEdge = "top"
	base.SpeakReplies = false
	ctl := newStub(t, base)
	s := &state{ctl: ctl}
	s.open()

	// User edits only Effort; the external change switches agent, model and HUD edge.
	// The untouched selection and edge follow; Effort stays edited.
	s.form.Effort = "low"
	s.edited()
	elsewhere := base
	elsewhere.Agent = core.AgentCodex
	elsewhere.Model = "gpt-6.3-astra"
	elsewhere.HUDEdge = "bottom"
	elsewhere.SpeakReplies = true
	if err := ctl.Controller.UpdateSettings(elsewhere); err != nil {
		t.Fatal(err)
	}
	s.save()
	if s.failed != "" {
		t.Fatalf("save failed: %s", s.failed)
	}
	want := elsewhere
	want.Effort = "low"
	if got := ctl.Controller.Settings(); got != want {
		t.Errorf("saved %+v, want %+v", got, want)
	}

	// Now the user edits Model; an external agent switch must not pull the draft model
	// onto the new agent. The edited selection (old agent + chosen model) wins as a unit.
	s.form.SetModel("gpt-6.2-sol")
	s.edited()
	external := ctl.Controller.Settings()
	external.Agent = core.AgentOpenCode
	external.Model = "openai/gpt-6-astra"
	external.HUDEdge = "top"
	if err := ctl.Controller.UpdateSettings(external); err != nil {
		t.Fatal(err)
	}
	s.save()
	want = external
	want.Agent = core.AgentCodex
	want.Model = "gpt-6.2-sol"
	if got := ctl.Controller.Settings(); got != want {
		t.Errorf("after edited selection save: got %+v, want %+v", got, want)
	}
}

// TestSaveRebaseCanBecomeClean: if rebasing makes the edited drafts equal the fresh
// snapshot, save writes nothing and does not report Applied.
func TestSaveRebaseCanBecomeClean(t *testing.T) {
	base := core.DefaultSettings()
	ctl := newStub(t, base)
	s := &state{ctl: ctl}
	s.open()
	s.form.HUDEdge = "bottom"
	s.edited()
	fresh := base
	fresh.HUDEdge = "bottom"
	if err := ctl.Controller.UpdateSettings(fresh); err != nil {
		t.Fatal(err)
	}
	s.save()
	if ctl.updates != 0 || s.saved || s.failed != "" || s.dirty() {
		t.Errorf("after clean rebase save: updates %d saved %v failed %q dirty %v", ctl.updates, s.saved, s.failed, s.dirty())
	}
}

// TestAgentStateMethods: draft agent/model edits clear the right things, mark edited and
// drive effort visibility; after close they are inert.
func TestAgentStateMethods(t *testing.T) {
	set := core.DefaultSettings()
	set.Model = "claude-opus-4-7"
	ctl := newStub(t, set)
	s := &state{ctl: ctl}
	s.open()
	if s.agent() != core.AgentClaude {
		t.Errorf("agent() = %q, want claude", s.agent())
	}
	if !s.effortVisible() {
		t.Error("effort hidden for Claude")
	}
	if s.setAgent(core.AgentClaude) || s.setAgent("") {
		t.Error("no-op agent pick reported a change")
	}
	if s.setModel("claude-sonnet-4-7") != true || s.setModel("claude-sonnet-4-7") {
		t.Error("setModel change detection wrong")
	}
	if !s.dirty() {
		t.Error("setModel did not dirty the form")
	}
	// Switching to Codex clears the model and still shows effort.
	if !s.setAgent(core.AgentCodex) {
		t.Fatal("switch to Codex reported no change")
	}
	if s.form.Agent != core.AgentCodex || s.form.Model != "" {
		t.Errorf("after switch: Agent %q Model %q", s.form.Agent, s.form.Model)
	}
	if !s.effortVisible() {
		t.Error("effort hidden for Codex")
	}
	// OpenCode hides effort.
	if !s.setAgent(core.AgentOpenCode) || s.effortVisible() {
		t.Error("OpenCode: switch or effort visibility wrong")
	}
	s.close()
	if s.agent() != "" || s.setAgent(core.AgentClaude) || s.setModel("x") || s.effortVisible() {
		t.Error("closed state methods reported activity")
	}
}

// TestEvSettingsAndModelsIgnoredAfterClose: close is permanent for both event kinds.
func TestEvSettingsAndModelsIgnoredAfterClose(t *testing.T) {
	ctl := newStub(t, core.DefaultSettings())
	s := &state{ctl: ctl}
	s.open()
	s.close()
	reads := ctl.reads
	if s.apply(core.Event{Kind: core.EvSettings}) {
		t.Error("EvSettings changed closed state")
	}
	if s.apply(core.Event{Kind: core.EvModels, Models: &core.ModelList{Agent: core.AgentClaude}}) {
		t.Error("EvModels changed closed state")
	}
	if ctl.reads != reads {
		t.Errorf("closed EvSettings read Settings %d times", ctl.reads-reads)
	}
}

// yoloRefusal has the method the backend marks its Yolo refusal with.
type yoloRefusal struct{ requiresIdle bool }

func (e yoloRefusal) Error() string          { return "orchestrator: turn is running" }
func (e yoloRefusal) YoloRequiresIdle() bool { return e.requiresIdle }

// TestYoloRefusedWhileWorking: a Yolo save refused during a turn says when it will work,
// keeps every draft and leaves the live settings alone; the same Save succeeds once idle.
func TestYoloRefusedWhileWorking(t *testing.T) {
	base := core.DefaultSettings()
	ctl := newStub(t, base)
	var log appliedLog
	s := &state{ctl: ctl, applied: log.fn}
	s.open()

	s.form.Approvals = core.ApproveYolo
	s.form.HUDEdge = "bottom"
	s.edited()
	ctl.fail = fmt.Errorf("update settings: %w", yoloRefusal{true})
	s.save()

	if want := copybook.Text(copybook.YoloRequiresIdle); s.failed != want || s.saved {
		t.Errorf("refused Yolo: failed %q saved %v, want %q and false", s.failed, s.saved, want)
	}
	if s.form.Approvals != core.ApproveYolo || s.form.HUDEdge != "bottom" || !s.dirty() {
		t.Errorf("drafts after the refusal: approvals %q edge %q dirty %v, want both kept", s.form.Approvals, s.form.HUDEdge, s.dirty())
	}
	if got := ctl.Controller.Settings(); got != base || len(log.got) != 0 {
		t.Errorf("the refusal changed the live settings to %+v (%d applied), want %+v and none", got, len(log.got), base)
	}

	ctl.fail = nil
	s.save()
	want := base
	want.Approvals = core.ApproveYolo
	want.HUDEdge = "bottom"
	if s.failed != "" || !s.saved || s.dirty() {
		t.Errorf("retry when idle: failed %q saved %v dirty %v", s.failed, s.saved, s.dirty())
	}
	if got := ctl.Controller.Settings(); got != want || len(log.got) != 1 {
		t.Errorf("retry stored %+v (%d applied), want %+v once", got, len(log.got), want)
	}
}

// TestOtherSaveErrorsStayLiteral: only a true YoloRequiresIdle gets our copy.
func TestOtherSaveErrorsStayLiteral(t *testing.T) {
	for _, err := range []error{
		errors.New("settings are locked"),
		yoloRefusal{false},
		fmt.Errorf("update settings: %w", yoloRefusal{false}),
	} {
		ctl := newStub(t, core.DefaultSettings())
		s := &state{ctl: ctl}
		s.open()
		s.form.Approvals = core.ApproveYolo
		s.edited()
		ctl.fail = err
		s.save()
		if s.failed != err.Error() || !s.dirty() {
			t.Errorf("save refused with %v: failed %q dirty %v, want the error as it came", err, s.failed, s.dirty())
		}
	}
}
