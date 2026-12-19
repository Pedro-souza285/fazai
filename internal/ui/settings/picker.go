package settings

import (
	"github.com/diamondburned/gotk4/pkg/gdk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// pickerPageSize bounds the model rows that exist at once, however large the returned
// catalog is. The CLI-default row is separate and always exists.
const pickerPageSize = 8

// pickerPageSlice is one clamped page of a filtered catalog: page and pages are zero-based
// internally, start is inclusive and end exclusive.
type pickerPageSlice struct {
	page  int
	pages int
	start int
	end   int
}

// pickerSlice clamps page into the pages needed for total rows. An empty catalog still has
// one empty page, so the controls never show a zero denominator.
func pickerSlice(total, page int) pickerPageSlice {
	pages := (total + pickerPageSize - 1) / pickerPageSize
	if pages < 1 {
		pages = 1
	}
	if page < 0 {
		page = 0
	}
	if page >= pages {
		page = pages - 1
	}
	start := page * pickerPageSize
	end := start + pickerPageSize
	if end > total {
		end = total
	}
	return pickerPageSlice{page: page, pages: pages, start: start, end: end}
}

// pickerSelectionPage is the page containing id in models, or -1 when the selection is the
// CLI default or absent. IDs, never row positions, carry the selection across paging.
func pickerSelectionPage(models []core.ModelInfo, id string) int {
	if id == "" {
		return -1
	}
	for i, m := range models {
		if m.ID == id {
			return i / pickerPageSize
		}
	}
	return -1
}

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
// nothing about either. The match check is skipped when the filter kept every model and is
// otherwise a single scan of the filtered slice.
func pickerSelectionNote(v CatalogView) (string, bool) {
	if v.Loading || v.Err != "" || !v.Loaded || v.DefaultSelected || v.Selected == "" {
		return "", false
	}
	if v.SelectedUnavailable {
		return copybook.SettingsModelUnavailable(v.Selected), true
	}
	if len(v.Matches) != len(v.Models) && !modelListHas(v.Matches, v.Selected) {
		return copybook.Text(copybook.SettingsModelHiddenBySearch), true
	}
	return "", false
}

func modelListHas(models []core.ModelInfo, id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

// pickerKey is a key the picker handles itself. Modified chords stay unknown so GTK keeps
// its usual meaning; Enter and Space are never here because buttons activate natively.
type pickerKey int

const (
	pickerKeyUnknown pickerKey = iota
	pickerKeyUp
	pickerKeyDown
	pickerKeyHome
	pickerKeyEnd
	pickerKeyPageUp
	pickerKeyPageDown
)

func pickerKeyOf(keyval uint, mods gdk.ModifierType) pickerKey {
	if mods != 0 {
		return pickerKeyUnknown
	}
	switch keyval {
	case gdk.KEY_Up, gdk.KEY_KP_Up:
		return pickerKeyUp
	case gdk.KEY_Down, gdk.KEY_KP_Down:
		return pickerKeyDown
	case gdk.KEY_Home, gdk.KEY_KP_Home:
		return pickerKeyHome
	case gdk.KEY_End, gdk.KEY_KP_End:
		return pickerKeyEnd
	case gdk.KEY_Page_Up, gdk.KEY_KP_Page_Up:
		return pickerKeyPageUp
	case gdk.KEY_Page_Down, gdk.KEY_KP_Page_Down:
		return pickerKeyPageDown
	}
	return pickerKeyUnknown
}
