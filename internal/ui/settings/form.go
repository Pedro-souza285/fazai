// Package settings is the settings window's editable state (B-M3): a GTK-free value form the
// page binds its widgets to. newForm hydrates plain fields from a core.Settings snapshot;
// edits are plain field writes, so nothing is validated or sent until an explicit save.
// Fields the form does not edit — SpeakReplies now, future additions later — ride through
// untouched.
package settings

import (
	"fmt"
	"time"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
)

// updater is the slice of core.Controller save needs: the contract validates and applies the
// settings in memory before returning, so a nil error means they are live.
type updater interface {
	UpdateSettings(core.Settings) error
}

// Form is the editable copy of one settings snapshot. ContinueWithin is text ("3m0s") parsed
// with time.ParseDuration on save, so anything time.Duration.String can print — including
// sub-minute values — round-trips exactly; no unit is guessed. Agent is always a concrete
// kind: the empty setting means Claude and hydrates as Claude without becoming dirty.
type Form struct {
	Agent          core.AgentKind
	Model          string
	Effort         core.Effort
	Approvals      core.ApprovalMode
	NeedTakeover   bool
	ContinueWithin string
	Language       string
	ShowOverlay    bool
	HUDEdge        core.HUDEdge

	base core.Settings
}

// effectiveAgent maps the empty setting to Claude, the documented default.
func effectiveAgent(a core.AgentKind) core.AgentKind {
	if a == "" {
		return core.AgentClaude
	}
	return a
}

// EffortSupported reports whether agent has an effort setting; OpenCode hides it.
func EffortSupported(a core.AgentKind) bool {
	switch effectiveAgent(a) {
	case core.AgentClaude, core.AgentCodex:
		return true
	}
	return false
}

// newForm hydrates a form from set. Hydration only fills the fields: nothing is marked dirty
// and nothing is written.
func newForm(set core.Settings) *Form {
	f := &Form{base: set}
	f.Reset()
	return f
}

// Reset restores every field to the snapshot, discarding edits.
func (f *Form) Reset() {
	f.Agent = effectiveAgent(f.base.Agent)
	f.Model = f.base.Model
	f.Effort = f.base.Effort
	f.Approvals = f.base.Approvals
	f.NeedTakeover = f.base.NeedTakeover
	f.ContinueWithin = f.base.ContinueWithin.String()
	f.Language = f.base.Language
	f.ShowOverlay = f.base.ShowOverlay
	f.HUDEdge = f.base.HUDEdge
}

// SetAgent selects agent and clears Model on a real switch: a model ID belongs to the agent
// that listed it. Selecting Claude when the snapshot held the empty default is not a switch.
func (f *Form) SetAgent(a core.AgentKind) {
	a = effectiveAgent(a)
	if a == effectiveAgent(f.Agent) {
		f.Agent = a
		return
	}
	f.Agent = a
	f.Model = ""
}

// SetModel selects a model ID as listed by the agent, or "" for the CLI's own default.
func (f *Form) SetModel(id string) { f.Model = id }

// Dirty reports whether the fields differ from the snapshot; unparseable duration text counts
// as a change so the page keeps offering save until it is fixed.
func (f *Form) Dirty() bool {
	set, err := f.settings()
	return err != nil || set != f.base
}

// settings folds the fields over the snapshot, preserving SpeakReplies and any other field
// the form does not edit.
func (f *Form) settings() (core.Settings, error) {
	d, err := time.ParseDuration(f.ContinueWithin)
	if err != nil {
		return core.Settings{}, fmt.Errorf("settings: follow-up duration: %w", err)
	}
	set := f.base
	set.Agent = effectiveAgent(f.Agent)
	// Keep the empty default when the snapshot was empty and the draft is still Claude, so
	// hydration of the documented default is clean and writes nothing.
	if set.Agent == core.AgentClaude && f.base.Agent == "" {
		set.Agent = ""
	}
	set.Model = f.Model
	set.Effort = f.Effort
	set.Approvals = f.Approvals
	set.NeedTakeover = f.NeedTakeover
	set.ContinueWithin = d
	set.Language = f.Language
	set.ShowOverlay = f.ShowOverlay
	set.HUDEdge = f.HUDEdge
	return set, nil
}

// save is the only path to the controller, and the page calls it explicitly: an unchanged or
// invalid form never reaches UpdateSettings, and a failed save keeps the drafts so the user
// can fix and retry. On success the snapshot advances to what was saved and applied runs
// exactly once with it.
func (f *Form) save(ctl updater, applied func(core.Settings)) error {
	set, err := f.settings()
	if err != nil {
		return err
	}
	if set == f.base {
		return nil
	}
	if err := config.Validate(set); err != nil {
		return err
	}
	if err := ctl.UpdateSettings(set); err != nil {
		return err
	}
	f.base = set
	if applied != nil {
		applied(set)
	}
	return nil
}
