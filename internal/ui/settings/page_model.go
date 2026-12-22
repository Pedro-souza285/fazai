package settings

import (
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// state is the settings page without GTK: what the form holds, what the last save said, the
// latest notice and the Hex hint. Every Controller call it makes (Settings, Status,
// UpdateSettings) answers from memory without waiting on Claude, the network or the disk —
// the orchestrator persists in the background and reports a failed write as an EvNotice —
// so the page runs it on the GTK thread and saves are serialized by construction.
type state struct {
	ctl     core.Controller
	applied func(core.Settings)

	form           *Form          // nil until the first open
	failed         string         // the last refused save's error, kept while its drafts are: until a save, discard or a clean form
	saved          bool           // the last save wrote (the header says Applied); any edit or reopen clears it
	notice         string         // the latest EvNotice, whatever it is about, until dismissed
	hex            string         // Health.Hex: "" while Hex is fine
	agentHealth    string         // Health.Claude from the latest check ("" = fine)
	agentHealthFor core.AgentKind // the agent that check belongs to
	closed         bool
	cat            catalog // model lists fetched on demand and the search query
}

// open hydrates the form on the first call and later rebases it on the controller's current
// settings: drafts the user changed survive, untouched fields follow the snapshot, and a
// refusal stays as long as the form is still dirty. It never writes. Health is read once, here; EvHealth keeps it current afterwards. It reports
// whether the page is still usable.
func (s *state) open() bool {
	if s.closed {
		return false
	}
	fresh := s.ctl.Settings()
	if s.form == nil {
		s.form = newForm(fresh)
		h := s.ctl.Status().Health
		s.hex, s.agentHealth = h.Hex, h.Claude
		s.agentHealthFor = effectiveAgent(fresh.Agent)
	} else {
		s.rebaseForm(fresh)
	}
	s.saved = false
	s.dropStaleFailure()
	return true
}

// dirty reports whether there is anything for Save to do.
func (s *state) dirty() bool {
	return !s.closed && s.form != nil && s.form.Dirty()
}

// edited records a user edit: an earlier "Applied" no longer describes the form, and a
// refusal no longer does once the form is back to the saved settings.
func (s *state) edited() {
	s.saved = false
	s.dropStaleFailure()
}

// dropStaleFailure clears a refusal once there is nothing left to save: it was about drafts
// that are gone, and with Save and Discard both off nothing else could clear it.
func (s *state) dropStaleFailure() {
	if s.form != nil && !s.form.Dirty() {
		s.failed = ""
	}
}

// save rebases onto the controller's current settings before writing, so an external change
// that arrived without (or before) EvSettings moves untouched fields while edited drafts
// win. Then it writes once through Form.save, which owns validation (config.Validate) and
// the controller call. A clean form writes nothing and says nothing. A refusal keeps every
// draft and the error; success clears the error and, through Form.save, calls applied once.
// When that success changed the effective agent, one Recheck follows because Setup may never
// be built to check the new CLI.
func (s *state) save() {
	if !s.dirty() {
		return
	}
	beforeAgent := effectiveAgent(s.form.base.Agent)
	if s.ctl != nil {
		fresh := s.ctl.Settings()
		beforeAgent = effectiveAgent(fresh.Agent)
		s.rebaseForm(fresh)
	}
	if !s.form.Dirty() {
		s.dropStaleFailure()
		return
	}
	if err := s.form.save(s.ctl, s.applied); err != nil {
		s.failed, s.saved = saveFailure(err), false
		return
	}
	s.failed, s.saved = "", true
	if s.ctl != nil && beforeAgent != effectiveAgent(s.form.base.Agent) {
		s.invalidateHealthOnSavedAgentChange(beforeAgent)
		s.ctl.Recheck()
	}
}

// saveFailure is the text shown for a refused save: our copy when Yolo has to wait until
// fazai is idle, otherwise the error as it came.
func saveFailure(err error) string {
	if text := copybook.YoloRefusal(err); text != "" {
		return text
	}
	return err.Error()
}

// discard drops every draft and the last error.
func (s *state) discard() {
	if s.closed || s.form == nil {
		return
	}
	before := s.agent()
	s.form.Reset()
	s.clearQueryForAgentChange(before)
	s.failed, s.saved = "", false
}

// apply takes the events the page shows and reports whether anything visible changed. A
// notice is shown as it came, whatever it is about: the page never guesses from its words.
func (s *state) apply(ev core.Event) bool {
	if s.closed {
		return false
	}
	switch ev.Kind {
	case core.EvNotice:
		if ev.Text == "" || ev.Text == s.notice {
			return false
		}
		s.notice = ev.Text
		return true
	case core.EvHealth:
		if ev.Health == nil {
			return false
		}
		healthFor := s.savedAgent()
		if ev.Health.Hex == s.hex && ev.Health.Claude == s.agentHealth && healthFor == s.agentHealthFor {
			return false
		}
		s.hex = ev.Health.Hex
		s.agentHealth = ev.Health.Claude
		s.agentHealthFor = healthFor
		return true
	case core.EvModels:
		return s.applyModels(ev.Models)
	case core.EvSettings:
		if s.ctl == nil || s.form == nil {
			return false
		}
		fresh := s.ctl.Settings()
		if sameSettings(fresh, s.form.base) {
			return false
		}
		s.rebaseForm(fresh)
		s.saved = false
		s.dropStaleFailure()
		return true
	}
	return false
}

// agent is the effective draft agent; the empty setting is Claude. Before the first open —
// and after close — there is none.
func (s *state) agent() core.AgentKind {
	if s.closed || s.form == nil {
		return ""
	}
	return effectiveAgent(s.form.Agent)
}

// setAgent picks the draft agent; a real switch clears the draft model and the model search.
// It reports whether anything in the selection changed.
func (s *state) setAgent(a core.AgentKind) bool {
	if s.closed || s.form == nil {
		return false
	}
	beforeAgent, beforeModel := effectiveAgent(s.form.Agent), s.form.Model
	s.form.SetAgent(a)
	if effectiveAgent(s.form.Agent) == beforeAgent && s.form.Model == beforeModel {
		return false
	}
	s.clearQueryForAgentChange(beforeAgent)
	s.edited()
	return true
}

// setModel picks a draft model ID ("" = CLI default) and reports whether it changed.
func (s *state) setModel(id string) bool {
	if s.closed || s.form == nil || s.form.Model == id {
		return false
	}
	s.form.SetModel(id)
	s.edited()
	return true
}

// effortVisible reports whether the draft agent supports effort; OpenCode hides it.
func (s *state) effortVisible() bool {
	if s.closed || s.form == nil {
		return false
	}
	return EffortSupported(s.form.Agent)
}

// sameSettings compares the effective settings: the empty agent and explicit Claude are the
// same choice, even though the snapshot may keep either spelling.
func sameSettings(a, b core.Settings) bool {
	a.Agent = effectiveAgent(a.Agent)
	b.Agent = effectiveAgent(b.Agent)
	return a == b
}

// rebaseForm moves the draft onto fresh settings. If that changes the visible agent, the
// model search starts over for it; if it changes the saved agent, the prior agent check is
// invalidated.
func (s *state) rebaseForm(fresh core.Settings) {
	beforeDraft, beforeSaved := s.agent(), s.savedAgent()
	s.form.rebase(fresh)
	s.clearQueryForAgentChange(beforeDraft)
	s.invalidateHealthOnSavedAgentChange(beforeSaved)
}

// clearQueryForAgentChange clears the search when the draft agent after an operation differs
// from before. The query is deliberately not per-agent: returning to an agent starts empty.
func (s *state) clearQueryForAgentChange(before core.AgentKind) {
	if s.agent() != before && s.cat.query != "" {
		s.cat.setQuery("")
	}
}

// invalidateHealthOnSavedAgentChange drops the last agent check whenever the saved agent
// changes, even when a later change returns to the checked agent before EvHealth arrives.
func (s *state) invalidateHealthOnSavedAgentChange(before core.AgentKind) {
	if s.savedAgent() != before {
		s.agentHealth, s.agentHealthFor = "", ""
	}
}

// savedAgent is the agent in the latest settings snapshot the form knows. The base advances
// on open, EvSettings and the pre-save rebase, so rendering never reads Settings again.
func (s *state) savedAgent() core.AgentKind {
	if s.closed || s.form == nil {
		return ""
	}
	return effectiveAgent(s.form.base.Agent)
}

// requestModelsForDraft asks for the draft agent's catalog when nothing is in flight and
// nothing is cached.
func (s *state) requestModelsForDraft() {
	agent := s.agent()
	if agent == "" {
		return
	}
	view := s.catalogView(agent)
	if !view.Loading && !view.Loaded {
		s.requestModels(agent)
	}
}

// dismiss hides the current notice.
func (s *state) dismiss() { s.notice = "" }

// close is permanent: the callback and controller are released, cached catalog state is
// dropped, and every later call is a no-op.
func (s *state) close() {
	s.closed = true
	s.ctl = nil
	s.applied = nil
	s.cat = catalog{}
}

// rebase moves the form onto a fresh snapshot. Agent and Model are one selection: if both
// drafts still equal the old snapshot's selection they both take the fresh selection; if
// either was edited the draft selection stays together, so a model never pairs with the
// wrong agent. Other fields whose draft still equals the old snapshot take the fresh value;
// edited ones keep the draft. Fields the form does not edit (SpeakReplies) come from the
// fresh snapshot.
func (f *Form) rebase(fresh core.Settings) {
	old := f.base
	if effectiveAgent(f.Agent) == effectiveAgent(old.Agent) && f.Model == old.Model {
		f.Agent = effectiveAgent(fresh.Agent)
		f.Model = fresh.Model
	} else {
		f.Agent = effectiveAgent(f.Agent)
	}
	if f.Effort == old.Effort {
		f.Effort = fresh.Effort
	}
	if f.Approvals == old.Approvals {
		f.Approvals = fresh.Approvals
	}
	if f.NeedTakeover == old.NeedTakeover {
		f.NeedTakeover = fresh.NeedTakeover
	}
	if d, err := time.ParseDuration(f.ContinueWithin); err == nil && d == old.ContinueWithin {
		f.ContinueWithin = fresh.ContinueWithin.String()
	}
	if f.Language == old.Language {
		f.Language = fresh.Language
	}
	if f.ShowOverlay == old.ShowOverlay {
		f.ShowOverlay = fresh.ShowOverlay
	}
	if f.HUDEdge == old.HUDEdge {
		f.HUDEdge = fresh.HUDEdge
	}
	f.base = fresh
}
