package settings

import (
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// pickerSetupStatus is the setup line. Health belongs only to the saved agent and only
// when HealthChecked says the latest check really covered it; catalog availability never
// enters this line. The reason is the backend's literal text and is shown verbatim: it may
// be a failure diagnosis or the agent-change in-progress notice, not always a failure.
func pickerSetupStatus(v CatalogView) string {
	if !v.Saved {
		return copybook.Text(copybook.SettingsSetupSavedOnly)
	}
	if !v.HealthChecked {
		return copybook.Text(copybook.SettingsSetupUnchecked)
	}
	if v.Health != "" {
		return v.Health
	}
	return copybook.Text(copybook.SettingsSetupPassed)
}

// pickerCatalogStatus is the catalog line for the draft agent: request state first, then a
// literal backend failure, then the answer's size.
func pickerCatalogStatus(v CatalogView) string {
	if v.Loading {
		return copybook.Text(copybook.SettingsModelsLoading)
	}
	if v.Loaded && v.Err != "" {
		return copybook.SettingsModelsFailed(v.Err)
	}
	if !v.Loaded {
		return copybook.Text(copybook.SettingsModelsUnchecked)
	}
	if len(v.Models) == 0 {
		return copybook.Text(copybook.SettingsModelsNone)
	}
	return copybook.SettingsModelsCount(len(v.Models))
}

// pickerSelectionNote explains the one non-obvious selection state. A missing ID is a
// problem only after a successful list proves it absent (state's SelectedUnavailable); an ID
// filtered out by search stays selected and is only hidden. Loading and failed lists say
// nothing about either. selectedListed is the single match lookup already made for paging.
func pickerSelectionNote(v CatalogView, selectedListed bool) (string, bool) {
	if v.Loading || v.Err != "" || !v.Loaded || v.DefaultSelected || v.Selected == "" {
		return "", false
	}
	if v.SelectedUnavailable {
		return copybook.SettingsModelUnavailable(v.Selected), true
	}
	if !selectedListed {
		return copybook.Text(copybook.SettingsModelHiddenBySearch), true
	}
	return "", false
}

// modelRowDisplay is one returned model's visible title, meta line and accessible
// description. The meta line always carries the exact ID; the default model is marked
// without hiding what ID will be saved.
func modelRowDisplay(m core.ModelInfo) (title, meta, hint string) {
	title = m.Name
	if title == "" {
		title = m.ID
	}
	meta = m.ID
	if m.Default {
		meta = copybook.SettingsModelDefaultMeta(m.ID)
		hint = copybook.Text(copybook.SettingsModelAgentDefault)
	}
	return title, meta, hint
}
