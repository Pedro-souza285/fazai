package settings

import (
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// state is the settings page without GTK: what the form holds, what the last save said, the
// latest notice and the Hex hint. Every Controller call it makes (Settings, Status,
// UpdateSettings) answers from memory without waiting on Claude, the network or the disk —
// the orchestrator persists in the background and reports a failed write as an EvNotice —
// so the page runs it on the GTK thread and saves are serialized by construction.
type state struct {
	ctl     core.Controller
	applied func(core.Settings)

	form   *Form  // nil until the first open
	failed string // the last refused save's error, kept while its drafts are: until a save, discard or a clean form
	saved  bool   // the last save wrote (the header says Applied); any edit or reopen clears it
	notice string // the latest EvNotice, whatever it is about, until dismissed
	hex    string // Health.Hex: "" while Hex is fine
	closed bool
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
		s.hex = s.ctl.Status().Health.Hex
	} else {
		s.form.rebase(fresh)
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

// save writes the form once through Form.save, which owns validation (config.Validate) and
// the controller call. A clean form writes nothing and says nothing. A refusal keeps every
// draft and the error; success clears the error and, through Form.save, calls applied once.
func (s *state) save() {
	if !s.dirty() {
		return
	}
	if err := s.form.save(s.ctl, s.applied); err != nil {
		s.failed, s.saved = err.Error(), false
		return
	}
	s.failed, s.saved = "", true
}

// discard drops every draft and the last error.
func (s *state) discard() {
	if s.closed || s.form == nil {
		return
	}
	s.form.Reset()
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
		if ev.Health == nil || ev.Health.Hex == s.hex {
			return false
		}
		s.hex = ev.Health.Hex
		return true
	}
	return false
}

// dismiss hides the current notice.
func (s *state) dismiss() { s.notice = "" }

// close is permanent: the callback and controller are released and every later call is a
// no-op.
func (s *state) close() {
	s.closed = true
	s.ctl = nil
	s.applied = nil
}

// rebase moves the form onto a fresh snapshot. A field whose draft still equals the old
// snapshot takes the fresh value; an edited one keeps the draft, so reopening never loses
// work. Fields the form does not edit (SpeakReplies) come from the fresh snapshot.
func (f *Form) rebase(fresh core.Settings) {
	old := f.base
	if f.Model == old.Model {
		f.Model = fresh.Model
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
