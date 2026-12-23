package winhud

import (
	"slices"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/settings"
)

// The Windows settings window's controls without Windows: what they are, what the model's view
// makes them show and what using one does. The rules themselves are settings.Model's, shared
// with the GTK page.

// ctlID names a control. IDOK and IDCANCEL (1 and 2) stay free.
type ctlID int

const (
	ctlTitle ctlID = iota + 100
	ctlApplied
	ctlDiscard
	ctlSave
	ctlFailure
	ctlNotice
	ctlDismiss

	// Everything from here scrolls.
	ctlAgentHeading
	ctlAgentLabel
	ctlAgentHint
	ctlAgent0
	ctlAgent1
	ctlAgent2
	ctlSetupStatus
	ctlCatalogStatus
	ctlRetry
	ctlModelNote
	ctlSearchLabel
	ctlSearch
	ctlNoMatches
	ctlModelsLabel
	ctlModels
	ctlEffortLabel
	ctlEffortHint
	ctlEffort0
	ctlEffort1
	ctlEffort2
	ctlEffort3
	ctlEffort4
	ctlEffort5
	ctlApprovalsHeading
	ctlApprovalsLabel
	ctlApprovalsHint
	ctlApprove0
	ctlApprove1
	ctlApprove2
	ctlApprove3
	ctlYoloWarning
	ctlTakeover
	ctlTakeoverHint
	ctlDictationHeading
	ctlLanguageLabel
	ctlLanguageHint
	ctlLanguage
	ctlFollowUpLabel
	ctlFollowUpHint
	ctlFollowUp
	ctlScreenHeading
	ctlOverlay
	ctlOverlayHint
	ctlEdgeLabel
	ctlEdgeHint
	ctlEdge0
	ctlEdge1
	ctlHexStatus
)

// ctlKind is the native control a spec becomes.
type ctlKind uint8

const (
	kindText    ctlKind = iota // wrapped static text
	kindHeading                // a group's title
	kindButton
	kindRadio
	kindCheck
	kindEdit
	kindList
	kindMessage // read-only multiline edit: long backend text scrolls instead of clipping
)

type ctlSpec struct {
	id   ctlID
	kind ctlKind
	text string // fixed text, with its "&" mnemonic; "" for what the view fills in
}

// header reports a control above the scrolled body.
func (id ctlID) header() bool { return id < ctlAgentHeading }

// choiceGroup is one radio group: its first control and options, in order.
type choiceGroup struct {
	first   ctlID
	options []settings.Option
	value   func(settings.View) string
	pick    func(*settings.Model, string)
}

func choiceGroups() []choiceGroup {
	return []choiceGroup{
		{ctlAgent0, settings.AgentOptions(),
			func(v settings.View) string { return string(v.Form.Agent) },
			func(m *settings.Model, s string) { m.SetAgent(core.AgentKind(s)) }},
		{ctlEffort0, settings.EffortOptions(),
			func(v settings.View) string { return string(v.Form.Effort) },
			func(m *settings.Model, s string) { m.Edit(func(f *settings.Form) { f.Effort = core.Effort(s) }) }},
		{ctlApprove0, settings.ApprovalOptions(),
			func(v settings.View) string { return string(v.Form.Approvals) },
			func(m *settings.Model, s string) {
				m.Edit(func(f *settings.Form) { f.Approvals = core.ApprovalMode(s) })
			}},
		{ctlEdge0, settings.EdgeOptions(),
			func(v settings.View) string { return string(v.Form.HUDEdge) },
			func(m *settings.Model, s string) { m.Edit(func(f *settings.Form) { f.HUDEdge = core.HUDEdge(s) }) }},
	}
}

// mnemonic marks the first occurrence of key in text as its Alt shortcut.
func mnemonic(text string, key byte) string {
	for i := 0; i < len(text); i++ {
		if text[i] == key {
			return text[:i] + "&" + text[i:]
		}
	}
	return text
}

// settingsControls lists the controls as they read, top to bottom. creationOrder is the order
// they are made in.
func settingsControls() []ctlSpec {
	text := copybook.Text
	specs := []ctlSpec{
		{ctlTitle, kindHeading, text(copybook.SettingsTitle)},
		{ctlApplied, kindText, text(copybook.SettingsApplied)},
		{ctlDiscard, kindButton, mnemonic(text(copybook.SettingsDiscard), 'D')},
		{ctlSave, kindButton, mnemonic(text(copybook.SettingsSave), 'S')},
		{ctlFailure, kindMessage, ""},
		{ctlNotice, kindMessage, ""},
		{ctlDismiss, kindButton, mnemonic(text(copybook.SettingsDismiss), 'i')},
	}
	add := func(id ctlID, k ctlKind, s string) { specs = append(specs, ctlSpec{id, k, s}) }
	radios := func(first ctlID) {
		for _, g := range choiceGroups() {
			if g.first == first {
				for i, o := range g.options {
					add(first+ctlID(i), kindRadio, text(o.Label))
				}
			}
		}
	}

	add(ctlAgentHeading, kindHeading, text(copybook.SettingsGroupAgent))
	add(ctlAgentLabel, kindText, mnemonic(text(copybook.SettingsAgent), 'C'))
	add(ctlAgentHint, kindText, text(copybook.SettingsAgentHint))
	radios(ctlAgent0)
	add(ctlSetupStatus, kindText, "")
	add(ctlCatalogStatus, kindText, "")
	add(ctlRetry, kindButton, mnemonic(text(copybook.SettingsModelsRetry), 'R'))
	add(ctlModelNote, kindText, "")
	add(ctlSearchLabel, kindText, mnemonic(text(copybook.SettingsModelSearch), 'm'))
	add(ctlSearch, kindEdit, "")
	add(ctlNoMatches, kindText, text(copybook.SettingsModelsNoMatches))
	add(ctlModelsLabel, kindText, mnemonic(text(copybook.SettingsModelList), 'V'))
	add(ctlModels, kindList, "")
	add(ctlEffortLabel, kindText, mnemonic(text(copybook.SettingsEffort), 'E'))
	add(ctlEffortHint, kindText, text(copybook.SettingsEffortHint))
	radios(ctlEffort0)

	add(ctlApprovalsHeading, kindHeading, text(copybook.SettingsGroupApprovals))
	add(ctlApprovalsLabel, kindText, mnemonic(text(copybook.SettingsApprovals), 'A'))
	add(ctlApprovalsHint, kindText, text(copybook.SettingsApprovalsHint))
	radios(ctlApprove0)
	add(ctlYoloWarning, kindText, text(copybook.SettingsYoloWarning))
	add(ctlTakeover, kindCheck, mnemonic(text(copybook.SettingsTakeover), 't'))
	add(ctlTakeoverHint, kindText, text(copybook.SettingsTakeoverHint))

	add(ctlDictationHeading, kindHeading, text(copybook.SettingsGroupDictation))
	add(ctlLanguageLabel, kindText, mnemonic(text(copybook.SettingsLanguage), 'L'))
	add(ctlLanguageHint, kindText, text(copybook.SettingsLanguageHint))
	add(ctlLanguage, kindEdit, "")
	add(ctlFollowUpLabel, kindText, mnemonic(text(copybook.SettingsFollowUp), 'F'))
	add(ctlFollowUpHint, kindText, text(copybook.SettingsFollowUpHint))
	add(ctlFollowUp, kindEdit, "")

	add(ctlScreenHeading, kindHeading, text(copybook.SettingsGroupScreen))
	add(ctlOverlay, kindCheck, mnemonic(text(copybook.SettingsOverlay), 'k'))
	add(ctlOverlayHint, kindText, text(copybook.SettingsOverlayHint))
	add(ctlEdgeLabel, kindText, mnemonic(text(copybook.SettingsHUDEdge), 'p'))
	add(ctlEdgeHint, kindText, text(copybook.SettingsHUDEdgeHint))
	radios(ctlEdge0)
	add(ctlHexStatus, kindText, "")
	return specs
}

// creationOrder is the order the windows are made in, which is the tab order and what names an
// unlabelled edit or list: the text before it. So the hinted fields make their hint ahead of
// their label.
func creationOrder(specs []ctlSpec) []ctlSpec {
	out := slices.Clone(specs)
	for i := 2; i < len(out); i++ {
		if id := out[i].id; id == ctlLanguage || id == ctlFollowUp {
			out[i-2], out[i-1] = out[i-1], out[i-2]
		}
	}
	return out
}

// ctlState is what the view decides about one control. text applies only when setText is set,
// so fixed labels are left alone.
type ctlState struct {
	text                               string
	setText, hidden, disabled, checked bool
}

// modelList is the list's rows: the default entry, then the matches. selected is -1 when the
// draft model is not among the rows (hidden by the search, or no longer listed).
type modelList struct {
	rows     []string
	ids      []string
	selected int
}

func (l modelList) sameRows(o modelList) bool {
	return slices.Equal(l.rows, o.rows) && slices.Equal(l.ids, o.ids)
}

func modelsOf(v settings.View) modelList {
	l := modelList{
		rows:     []string{copybook.Text(copybook.SettingsModelDefault)},
		ids:      []string{""},
		selected: -1,
	}
	for _, m := range v.Catalog.Matches {
		title, meta, _ := settings.ModelRow(m)
		l.rows = append(l.rows, title+" — "+meta)
		l.ids = append(l.ids, m.ID)
	}
	if v.Ready {
		l.selected = slices.Index(l.ids, v.Catalog.Selected)
	}
	return l
}

// settingsStates maps the view to every control whose appearance depends on it.
func settingsStates(v settings.View) map[ctlID]ctlState {
	m := map[ctlID]ctlState{}
	message := func(id ctlID, s string) { m[id] = ctlState{text: s, setText: true, hidden: s == ""} }
	message(ctlFailure, v.Failed)
	message(ctlNotice, v.Notice)
	message(ctlSetupStatus, v.SetupStatus)
	message(ctlCatalogStatus, v.CatalogStatus)
	message(ctlModelNote, v.Note)
	message(ctlHexStatus, v.Hex)
	m[ctlDismiss] = ctlState{hidden: v.Notice == ""}
	m[ctlApplied] = ctlState{hidden: !v.Saved}
	m[ctlSave] = ctlState{disabled: !v.Dirty}
	m[ctlDiscard] = ctlState{disabled: !v.Dirty}
	m[ctlRetry] = ctlState{hidden: !v.RetryShown}
	m[ctlNoMatches] = ctlState{hidden: !v.NoMatches}
	m[ctlYoloWarning] = ctlState{hidden: !v.YoloWarning}

	effortHidden := v.Ready && !v.EffortVisible
	m[ctlEffortLabel] = ctlState{hidden: effortHidden}
	m[ctlEffortHint] = ctlState{hidden: effortHidden}
	for _, g := range choiceGroups() {
		for i, o := range g.options {
			id := g.first + ctlID(i)
			m[id] = ctlState{
				disabled: !v.Ready,
				checked:  v.Ready && g.value(v) == o.Value,
				hidden:   g.first == ctlEffort0 && effortHidden,
			}
		}
	}
	m[ctlTakeover] = ctlState{disabled: !v.Ready, checked: v.Form.NeedTakeover}
	m[ctlOverlay] = ctlState{disabled: !v.Ready, checked: v.Form.ShowOverlay}
	m[ctlSearch] = ctlState{disabled: !v.Ready, text: v.Catalog.Query, setText: true}
	m[ctlModels] = ctlState{disabled: !v.Ready}
	m[ctlLanguage] = ctlState{disabled: !v.Ready, text: v.Form.Language, setText: true}
	m[ctlFollowUp] = ctlState{disabled: !v.Ready, text: v.Form.ContinueWithin, setText: true}
	return m
}

// settingsClick is a button, radio or checkbox being used; checked is a checkbox's new state.
func settingsClick(m *settings.Model, id ctlID, checked bool) {
	switch id {
	case ctlSave:
		m.Save()
	case ctlDiscard:
		m.Discard()
	case ctlDismiss:
		m.Dismiss()
	case ctlRetry:
		m.RetryModels()
	case ctlTakeover:
		m.Edit(func(f *settings.Form) { f.NeedTakeover = checked })
	case ctlOverlay:
		m.Edit(func(f *settings.Form) { f.ShowOverlay = checked })
	default:
		for _, g := range choiceGroups() {
			if i := int(id - g.first); i >= 0 && i < len(g.options) {
				// Tabbing into a group clicks its checked choice, which is not an edit.
				if v := g.options[i].Value; v != g.value(m.View()) {
					g.pick(m, v)
				}
				return
			}
		}
	}
}

// settingsText is the user typing in a field.
func settingsText(m *settings.Model, id ctlID, s string) {
	switch id {
	case ctlSearch:
		m.SetQuery(s)
	case ctlLanguage:
		m.Edit(func(f *settings.Form) { f.Language = s })
	case ctlFollowUp:
		m.Edit(func(f *settings.Form) { f.ContinueWithin = s })
	}
}
