package settings

import (
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// pickerListMaxH caps the model list at six plain rows. With pickerPageSize rows per page
// the scroller moves inside the cap instead of pushing the rest of Settings down.
const pickerListMaxH = 6 * style.RowH

// modelPickerRow is one bounded row widget. The CLI-default row has id ""; every other row
// is one returned vision model whose ID is the selection value.
type modelPickerRow struct {
	id        string
	titleText string
	metaText  string
	hint      string
	btn       *gtk.ToggleButton
	title     *gtk.Label
	meta      *gtk.Label
}

// modelPicker is the inline searchable model picker. Only the rows of one page exist at a
// time. Row widgets are reused while the page's IDs stay the same, so selecting, paging
// within a page and unrelated repaints never recreate a focused row. view is a shallow copy
// of the state view: its slices remain the read-only cached catalog slices.
type modelPicker struct {
	host *Page

	box           *gtk.Box
	setupStatus   *gtk.Label
	catalogStatus *gtk.Label
	retry         *gtk.Button
	selectionNote *gtk.Label
	search        *gtk.Entry
	matchNote     *gtk.Label
	scroll        *gtk.ScrolledWindow
	list          *gtk.Box
	defaultRow    *modelPickerRow
	rows          []*modelPickerRow
	prev          *gtk.Button
	next          *gtk.Button
	pageLabel     *gtk.Label
	pager         *gtk.Box

	page       int
	view       CatalogView
	lastAgent  core.AgentKind
	lastSel    string
	lastLoaded bool
	lastErr    string
	lastModels int
	lastQuery  string
}

func newModelPicker(page *Page) *modelPicker {
	pk := &modelPicker{host: page}
	pk.box = gtk.NewBox(gtk.OrientationVertical, style.Space8)
	pk.box.AddCSSClass(style.ClassRow)

	pk.setupStatus = newWrapped("", style.ClassMeta)
	pk.box.Append(pk.setupStatus)

	catalogLine := gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	pk.catalogStatus = newWrapped("", style.ClassMeta)
	pk.catalogStatus.SetHExpand(true)
	pk.catalogStatus.SetVAlign(gtk.AlignCenter)
	catalogLine.Append(pk.catalogStatus)
	pk.retry = gtk.NewButtonWithLabel(copybook.Text(copybook.SettingsModelsRetry))
	pk.retry.SetVAlign(gtk.AlignCenter)
	describe(pk.retry, copybook.Text(copybook.SettingsModelsRetry), copybook.Text(copybook.SettingsModelsRetryHint))
	pk.retry.ConnectClicked(pk.onRetry)
	catalogLine.Append(pk.retry)
	pk.box.Append(catalogLine)

	pk.selectionNote = newWrapped("", style.ClassDescription)
	pk.box.Append(pk.selectionNote)

	pk.search = gtk.NewEntry()
	pk.search.SetHExpand(true)
	pk.search.SetPlaceholderText(copybook.Text(copybook.SettingsModelSearch))
	describe(pk.search, copybook.Text(copybook.SettingsModelSearch), copybook.Text(copybook.SettingsModelSearchHint))
	pk.search.ConnectChanged(pk.onSearch)
	pk.box.Append(pk.search)

	pk.matchNote = newWrapped(copybook.Text(copybook.SettingsModelsNoMatches), style.ClassDescription)
	pk.box.Append(pk.matchNote)

	pk.list = gtk.NewBox(gtk.OrientationVertical, 0)
	keys := gtk.NewEventControllerKey()
	keys.ConnectKeyPressed(func(keyval, _ uint, state gdk.ModifierType) bool {
		return pk.key(keyval, state)
	})
	pk.list.AddController(keys)
	pk.defaultRow = pk.newRow("", copybook.Text(copybook.SettingsModelDefault), "", copybook.Text(copybook.SettingsModelDefaultHint))
	pk.list.Append(pk.defaultRow.btn)

	pk.scroll = gtk.NewScrolledWindow()
	pk.scroll.SetPolicy(gtk.PolicyNever, gtk.PolicyAutomatic)
	pk.scroll.SetPropagateNaturalHeight(true)
	pk.scroll.SetMaxContentHeight(pickerListMaxH)
	pk.scroll.SetChild(pk.list)
	pk.box.Append(pk.scroll)

	pk.pager = gtk.NewBox(gtk.OrientationHorizontal, style.Space8)
	pager := pk.pager
	pk.prev = gtk.NewButtonWithLabel(copybook.Text(copybook.SettingsModelsPrevious))
	describe(pk.prev, copybook.Text(copybook.SettingsModelsPrevious), copybook.Text(copybook.SettingsModelsPreviousHint))
	pk.prev.ConnectClicked(pk.onPrev)
	pager.Append(pk.prev)
	pk.pageLabel = newLabel("", style.ClassMeta)
	pk.pageLabel.SetHExpand(true)
	pk.pageLabel.SetXAlign(0.5)
	pk.pageLabel.SetVAlign(gtk.AlignCenter)
	pager.Append(pk.pageLabel)
	pk.next = gtk.NewButtonWithLabel(copybook.Text(copybook.SettingsModelsNext))
	describe(pk.next, copybook.Text(copybook.SettingsModelsNext), copybook.Text(copybook.SettingsModelsNextHint))
	pk.next.ConnectClicked(pk.onNext)
	pager.Append(pk.next)
	pk.box.Append(pager)

	pk.render(CatalogView{})
	return pk
}

// newRow builds one row button. Visual text keeps the row compact; the accessible name
// always carries the unambiguous ID as well as the display name.
func (pk *modelPicker) newRow(id, title, meta, hint string) *modelPickerRow {
	r := &modelPickerRow{id: id, btn: gtk.NewToggleButton()}
	r.btn.AddCSSClass(style.ClassRow)
	inner := gtk.NewBox(gtk.OrientationHorizontal, style.Space12)
	r.title = newLabel("", style.ClassRowTitle)
	r.title.SetHExpand(true)
	r.title.SetEllipsize(pango.EllipsizeEnd)
	r.title.SetVAlign(gtk.AlignCenter)
	inner.Append(r.title)
	r.meta = newLabel("", style.ClassMeta, style.ClassMono)
	r.meta.SetEllipsize(pango.EllipsizeEnd)
	r.meta.SetVAlign(gtk.AlignCenter)
	inner.Append(r.meta)
	r.btn.SetChild(inner)
	r.set(title, meta, hint)
	r.btn.ConnectClicked(func() {
		if pk.host.st.closed || pk.host.st.form == nil {
			return
		}
		if !pk.host.st.setModel(id) {
			// Clicking the already selected toggle would otherwise flip its visual state off
			// even though the selection cannot become empty by clicking it away.
			pk.syncSelection()
			return
		}
		pk.host.render()
	})
	return r
}

// set updates one row's presentation. It does nothing when the text is unchanged, so an
// unrelated repaint touches neither the labels nor the button's accessible properties.
func (r *modelPickerRow) set(title, meta, hint string) {
	if r.titleText == title && r.metaText == meta && r.hint == hint {
		return
	}
	r.titleText, r.metaText, r.hint = title, meta, hint
	if r.title.Text() != title {
		r.title.SetText(title)
	}
	if r.meta.Text() != meta {
		r.meta.SetText(meta)
	}
	describe(r.btn, copybook.SettingsModelLabel(title, r.id), hint)
}

// modelRowDisplay is one returned model's visible title, meta line and accessible
// description. The meta line always carries the exact ID; an agent's own default is marked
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

// onSearch reindexes the cached catalog once and starts paging over the new matches. It is
// not a model edit: the selected ID is deliberately left alone when it filters out.
func (pk *modelPicker) onSearch() {
	if pk.host.syncing || pk.host.st.closed || pk.host.st.form == nil {
		return
	}
	if pk.host.st.setModelQuery(pk.search.Text()) {
		pk.page = 0
		pk.host.render()
	}
}

func (pk *modelPicker) onRetry() {
	if pk.host.st.retryModels(pk.view.Agent) {
		pk.page = 0
		pk.host.render()
	}
}

func (pk *modelPicker) onPrev() {
	pk.turnPage(-1, pk.prev)
}

func (pk *modelPicker) onNext() {
	pk.turnPage(1, pk.next)
}

// turnPage moves one page. If the activated boundary button is now insensitive while it has
// focus, focus lands on the first row instead of vanishing with the button.
func (pk *modelPicker) turnPage(delta int, button *gtk.Button) {
	s := pickerSlice(len(pk.view.Matches), pk.page)
	page := s.page + delta
	if page < 0 || page >= s.pages {
		return
	}
	pk.page = page
	pk.render(pk.view)
	if !button.Sensitive() && button.IsFocus() {
		pk.focusFirstRow()
	}
}

// render draws view. Paging and selection are derived only when the agent, selection or
// catalog changed, or when the query reset paging; a plain repaint and the user's own paging
// keep page as they are. Row widgets stay in place while the page's IDs are unchanged.
func (pk *modelPicker) render(v CatalogView) {
	pk.view = v
	agentChanged := v.Agent != pk.lastAgent
	selectionChanged := v.Selected != pk.lastSel
	catalogChanged := v.Loaded != pk.lastLoaded || v.Err != pk.lastErr || len(v.Models) != pk.lastModels
	queryChanged := v.Query != pk.lastQuery
	switch {
	case agentChanged:
		pk.page = 0
		if page := pickerSelectionPage(v.Matches, v.Selected); page >= 0 {
			pk.page = page
		}
	case selectionChanged || catalogChanged:
		if page := pickerSelectionPage(v.Matches, v.Selected); page >= 0 {
			pk.page = page
		}
	case queryChanged:
		pk.page = 0
	}
	pk.lastAgent = v.Agent
	pk.lastSel = v.Selected
	pk.lastLoaded = v.Loaded
	pk.lastErr = v.Err
	pk.lastModels = len(v.Models)
	pk.lastQuery = v.Query

	s := pickerSlice(len(v.Matches), pk.page)
	pk.page = s.page

	setLabelText(pk.setupStatus, pickerSetupStatus(v))
	setLabelText(pk.catalogStatus, pickerCatalogStatus(v))
	setShown(pk.retry, v.Loaded && v.Err != "" && !v.Loading)
	note, show := pickerSelectionNote(v)
	setLabelText(pk.selectionNote, note)
	setShown(pk.selectionNote, show)
	setShown(pk.matchNote, v.Query != "" && v.Loaded && v.Err == "" && len(v.Models) > 0 && len(v.Matches) == 0)

	pk.renderRows(v, s)
	pk.syncSelection()

	setLabelText(pk.pageLabel, copybook.SettingsModelsPage(s.page+1, s.pages))
	setSensitive(pk.prev, s.page > 0)
	setSensitive(pk.next, s.page+1 < s.pages)
	setShown(pk.pager, s.pages > 1)
	if s.pages <= 1 && (pk.prev.IsFocus() || pk.next.IsFocus()) {
		pk.focusFirstRow()
	}
}

// renderRows reuses the existing row widgets when the page still holds the same IDs and
// rebuilds them only when its slice changed. With pickerPageSize bounded rows this is the
// only place rows are created or removed.
func (pk *modelPicker) renderRows(v CatalogView, s pickerPageSlice) {
	desired := v.Matches[s.start:s.end]
	reuse := len(pk.rows) == len(desired)
	if reuse {
		for i, m := range desired {
			if pk.rows[i].id != m.ID {
				reuse = false
				break
			}
		}
	}
	if reuse {
		for i, m := range desired {
			title, meta, hint := modelRowDisplay(m)
			pk.rows[i].set(title, meta, hint)
		}
		return
	}
	for _, r := range pk.rows {
		pk.list.Remove(r.btn)
	}
	pk.rows = pk.rows[:0]
	for _, m := range desired {
		title, meta, hint := modelRowDisplay(m)
		r := pk.newRow(m.ID, title, meta, hint)
		pk.rows = append(pk.rows, r)
		pk.list.Append(r.btn)
	}
}

// syncSelection presses exactly the visible row whose ID is the draft selection. A selected
// model on another page, or filtered out, presses nothing here but remains the draft.
func (pk *modelPicker) syncSelection() {
	setRowSelected(pk.defaultRow, pk.defaultRow.id == pk.view.Selected)
	for _, r := range pk.rows {
		setRowSelected(r, r.id == pk.view.Selected)
	}
}

func setRowSelected(r *modelPickerRow, on bool) {
	if r.btn.Active() != on {
		r.btn.SetActive(on)
	}
	if r.btn.HasCSSClass(style.ClassSelected) != on {
		if on {
			r.btn.AddCSSClass(style.ClassSelected)
		} else {
			r.btn.RemoveCSSClass(style.ClassSelected)
		}
	}
}

// key handles only the unmodified picker keymap pinned by picker_test. Movement is over the
// filtered catalog as one logical list: arrows cross page edges, Home/End cover the whole
// list and Page Up/Down preserve the row position where possible.
func (pk *modelPicker) key(keyval uint, mods gdk.ModifierType) bool {
	k := pickerKeyOf(keyval, mods)
	if k == pickerKeyUnknown {
		return false
	}
	total := len(pk.view.Matches)
	if total == 0 {
		return true
	}
	s := pickerSlice(total, pk.page)
	focused := -1
	for i, r := range pk.rows {
		if r.btn.IsFocus() {
			focused = i
			break
		}
	}
	onDefault := pk.defaultRow.btn.IsFocus()

	page, index := s.page, focused
	focusDefault := false
	switch k {
	case pickerKeyHome:
		page, index = 0, 0
	case pickerKeyEnd:
		page = s.pages - 1
		end := pickerSlice(total, page)
		index = end.end - end.start - 1
	case pickerKeyPageDown, pickerKeyPageUp:
		if focused < 0 {
			index = 0
		}
		if k == pickerKeyPageDown {
			if page+1 == s.pages {
				return true
			}
			page++
		} else {
			if page == 0 {
				return true
			}
			page--
		}
		end := pickerSlice(total, page)
		if count := end.end - end.start; index >= count {
			index = count - 1
		}
	case pickerKeyDown:
		switch {
		case onDefault || focused < 0:
			index = 0
		case focused+1 < s.end-s.start:
			index = focused + 1
		case page+1 < s.pages:
			page, index = page+1, 0
		default:
			return true
		}
	case pickerKeyUp:
		switch {
		case onDefault:
			return true
		case focused > 0:
			index = focused - 1
		case focused == 0 && page > 0:
			page--
			end := pickerSlice(total, page)
			index = end.end - end.start - 1
		case focused == 0:
			focusDefault = true
		default:
			page = s.pages - 1
			end := pickerSlice(total, page)
			index = end.end - end.start - 1
		}
	}

	pk.page = page
	pk.render(pk.view)
	if focusDefault {
		pk.defaultRow.btn.GrabFocus()
		return true
	}
	if index >= 0 && index < len(pk.rows) {
		pk.rows[index].btn.GrabFocus()
	}
	return true
}

func (pk *modelPicker) focusFirstRow() {
	if len(pk.rows) > 0 {
		pk.rows[0].btn.GrabFocus()
		return
	}
	pk.defaultRow.btn.GrabFocus()
}

// Widget property helpers: only touch GTK when the value really changes, so a repaint that
// changes nothing leaves focus and row widgets alone.
type labelText interface {
	Text() string
	SetText(string)
}

func setLabelText(l labelText, text string) {
	if l.Text() != text {
		l.SetText(text)
	}
}

type visibility interface {
	Visible() bool
	SetVisible(bool)
}

func setShown(w visibility, show bool) {
	if w.Visible() != show {
		w.SetVisible(show)
	}
}

type sensitivity interface {
	Sensitive() bool
	SetSensitive(bool)
}

func setSensitive(w sensitivity, on bool) {
	if w.Sensitive() != on {
		w.SetSensitive(on)
	}
}
