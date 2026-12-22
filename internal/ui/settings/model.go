package settings

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// Model is the settings page without widgets, for a UI that lives outside this package (the
// Windows window). It follows the same draft, save, discard and external change rules as
// Page, because both drive the same state. It is not safe for concurrent use.
type Model struct{ st state }

// View is everything such a UI shows.
type View struct {
	Ready bool // hydrated by Open; until then there is nothing to edit
	Form  Form // a copy of the draft; its Agent is concrete once Ready

	Dirty, Saved bool
	Failed       string // the failure line, "" when the last save wasn't refused
	Notice       string
	Hex          string // the Hex problem, "" while Hex is fine

	EffortVisible, YoloWarning bool

	Catalog       CatalogView
	SetupStatus   string
	CatalogStatus string
	Note          string // about the selected model, "" when there is nothing to say
	RetryShown    bool
	NoMatches     bool
}

// NewModel makes a model that reads and writes nothing until Open. applied runs once per
// successful save with the saved settings.
func NewModel(ctl core.Controller, applied func(core.Settings)) *Model {
	return &Model{st: state{ctl: ctl, applied: applied}}
}

// Open hydrates or rebases the draft when the page is presented.
func (m *Model) Open() {
	if m.st.open() {
		m.st.requestModelsForDraft()
	}
}

// Apply takes a controller event and reports whether the view changed.
func (m *Model) Apply(ev core.Event) bool {
	if !m.st.apply(ev) {
		return false
	}
	if ev.Kind == core.EvSettings {
		m.st.requestModelsForDraft()
	}
	return true
}

// Save writes the draft. A refusal keeps the draft and shows in View.Failed.
func (m *Model) Save() {
	m.st.save()
	m.st.requestModelsForDraft()
}

// Discard drops the draft and the last error.
func (m *Model) Discard() {
	m.st.discard()
	m.st.requestModelsForDraft()
}

// Dismiss hides the notice.
func (m *Model) Dismiss() { m.st.dismiss() }

// SetAgent picks the draft agent.
func (m *Model) SetAgent(a core.AgentKind) {
	if m.st.setAgent(a) {
		m.st.requestModelsForDraft()
	}
}

// SetModel picks the draft model; "" is the agent's default.
func (m *Model) SetModel(id string) { m.st.setModel(id) }

// SetQuery filters the model list.
func (m *Model) SetQuery(q string) {
	if m.st.form != nil {
		m.st.setModelQuery(q)
	}
}

// RetryModels asks again for a list that failed.
func (m *Model) RetryModels() { m.st.retryModels(m.st.agent()) }

// Edit changes any other field of the draft. Agent and model go through SetAgent and
// SetModel, which keep the two consistent.
func (m *Model) Edit(set func(*Form)) {
	if m.st.closed || m.st.form == nil {
		return
	}
	set(m.st.form)
	m.st.edited()
}

// View reads the current state without changing it.
func (m *Model) View() View {
	v := View{Notice: m.st.notice, Hex: m.st.hex}
	if m.st.failed != "" {
		v.Failed = copybook.SettingsSaveFailed(m.st.failed)
	}
	if m.st.closed || m.st.form == nil {
		return v
	}
	v.Ready, v.Form = true, *m.st.form
	v.Dirty, v.Saved = m.st.dirty(), m.st.saved
	v.EffortVisible = m.st.effortVisible()
	v.YoloWarning = m.st.form.Approvals == core.ApproveYolo
	c := m.st.catalogView(m.st.agent())
	v.Catalog = c
	v.SetupStatus = pickerSetupStatus(c)
	v.CatalogStatus = pickerCatalogStatus(c)
	listed := false
	for _, mi := range c.Matches {
		if mi.ID == c.Selected {
			listed = true
			break
		}
	}
	v.Note, _ = pickerSelectionNote(c, listed)
	v.RetryShown = c.Loaded && c.Err != "" && !c.Loading
	v.NoMatches = c.Query != "" && c.Loaded && c.Err == "" && len(c.Models) > 0 && len(c.Matches) == 0
	return v
}

// ModelRow is a listed model's visible title, meta line (which carries the exact ID) and
// description.
func ModelRow(mi core.ModelInfo) (title, meta, hint string) { return modelRowDisplay(mi) }
