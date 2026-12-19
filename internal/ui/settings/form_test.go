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
