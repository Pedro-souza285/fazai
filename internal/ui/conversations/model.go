package conversations

import (
	"slices"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// Source is the part of core.Controller the model uses. Reading never switches the active session.
type Source interface {
	Conversations() ([]core.ConversationInfo, error)
	LoadConversation(id string) (core.Conversation, error)
	DeleteConversation(id string) error
	NewConversation()
}

// Options wires a Model to its host.
type Options struct {
	// Post runs fn on the GTK main thread and reports false once the loop is gone. Worker results
	// are delivered through it; it must not run fn inline on the calling goroutine.
	Post func(fn func()) bool
	// Notify is called on the main thread after View changed.
	Notify func()
	// CurrentID is the active conversation's id (Status().Conversation.ID). A reset event changes it.
	CurrentID string
}

// ListState is the history list's loading state.
type ListState int

const (
	ListLoading ListState = iota // no answer yet
	ListReady                    // Rows holds the history
	ListEmpty                    // loaded, nothing saved yet
	ListFailed                   // loaded nothing and the store reported why (ListNotice)
)

// DetailState is the selected conversation's loading state.
type DetailState int

const (
	DetailNone    DetailState = iota // nothing selected
	DetailLoading                    // selected, messages not here yet
	DetailReady
	DetailFailed // see Detail.Err
)

// Row is one history entry.
type Row struct {
	ID       string
	Title    string
	Started  time.Time
	Updated  time.Time
	Turns    int
	Current  bool // the active conversation (found by id, not by position)
	Selected bool
	Deleting bool // a delete is waiting for the controller's answer
}

// Detail is the selected conversation. Messages is shared between views until it changes and must
// not be modified.
type Detail struct {
	ID       string
	State    DetailState
	Archived bool // read-only history, not the active conversation
	Title    string
	Started  time.Time
	Updated  time.Time
	Messages []core.Message
	Err      string // why loading failed
}

// Delete is the two-step delete state.
type Delete struct {
	ArmedID   string // the id the user must confirm; empty when not asking
	PendingID string // the id whose delete call hasn't returned yet
}

// View is an immutable snapshot for rendering; its slices are shared until the model changes them.
type View struct {
	List       ListState
	Rows       []Row
	SelectedID string
	CurrentID  string
	Detail     Detail
	Delete     Delete
	Notice     string // a delete failed or an entry came back; stays until Dismiss or the next delete
	ListNotice string // the store couldn't read some saved conversations; follows the last list
}

// maxDeleted bounds how many deleted ids are watched for an asynchronous store failure.
const maxDeleted = 16

// View parts that are rebuilt only when something they show changed.
const (
	partRows uint8 = 1 << iota
	partDetail
)

type deletedEntry struct{ id, title string }

// Model is confined to the main thread. Call Refresh once after creating it.
//
// The fields below the view are the only truth; the cached view is rebuilt from them by sync, at
// the end of every call that can change it, so View itself never writes.
type Model struct {
	src    Source
	post   func(func()) bool
	notify func()
	spawn  func(func()) // runs blocking Source calls; a goroutine unless a test says otherwise

	closed bool
	view   View
	parts  uint8 // view parts to rebuild at the next sync

	current  string
	rows     []core.ConversationInfo
	list     ListState
	listErr  string
	notice   string
	gen      int // bumped whenever an in-flight list reply may predate a delete
	listBusy bool
	listDirt bool

	selected string
	picked   bool // the user chose a row, so the model doesn't choose for them

	detailState DetailState
	detail      core.Conversation
	detailErr   string
	epoch       int // bumped whenever the selection changes; a detail reply from another epoch is stale
	detailBusy  bool
	detailDirt  bool

	armed   string
	pending string
	deleted []deletedEntry
}

// NewModel returns a model reading from src; blocking calls run on goroutines.
func NewModel(src Source, opts Options) *Model {
	return newModel(src, opts, func(f func()) { go f() })
}

func newModel(src Source, opts Options, spawn func(func())) *Model {
	m := &Model{src: src, post: opts.Post, notify: opts.Notify, spawn: spawn, current: opts.CurrentID, parts: partRows | partDetail}
	m.sync()
	return m
}

// View returns the current snapshot. It only reads.
func (m *Model) View() View { return m.view }

// Close ends the model: later worker results and calls are dropped and Notify is never called again.
func (m *Model) Close() {
	m.closed = true
	m.notify = nil
}

// Refresh reloads the list and the selected conversation. Overlapping refreshes coalesce.
func (m *Model) Refresh() {
	if m.closed {
		return
	}
	defer m.flush()
	m.startList()
	m.startDetail()
}

// Select selects a listed row at once: its detail starts loading and a pending delete question is
// dropped. Selecting the row again retries a failed load. It reports whether the row exists.
func (m *Model) Select(id string) bool {
	if m.closed || id == m.pending || m.indexOf(id) < 0 {
		return false
	}
	defer m.flush()
	m.picked = true
	if id == m.selected {
		if m.detailState == DetailFailed {
			m.epoch++
			m.detailState, m.detailErr = DetailLoading, ""
			m.touch(partDetail)
			m.startDetail()
		}
		return true
	}
	m.selectRow(id)
	return true
}

// RequestDelete asks to delete the selected row; ConfirmDelete with the same id completes it.
func (m *Model) RequestDelete(id string) bool {
	if m.closed || m.pending != "" || id == "" || id != m.selected || m.indexOf(id) < 0 {
		return false
	}
	defer m.flush()
	m.armed = id
	return true
}

// CancelDelete drops the delete question.
func (m *Model) CancelDelete() {
	if m.closed {
		return
	}
	defer m.flush()
	m.armed = ""
}

// ConfirmDelete deletes id when it is exactly the armed id and still the selected row. The row
// stays, marked Deleting, until the controller answers; one delete runs at a time.
func (m *Model) ConfirmDelete(id string) bool {
	if m.closed || m.pending != "" || id == "" || id != m.armed || id != m.selected {
		return false
	}
	defer m.flush()
	m.armed, m.pending, m.notice = "", id, ""
	m.gen++ // list replies already in flight may still contain the row
	m.touch(partRows)
	src, post, title := m.src, m.post, m.titleOf(id)
	m.spawn(func() {
		err := src.DeleteConversation(id)
		post(func() { m.deleteDone(id, title, err) })
	})
	return true
}

// DismissNotice clears Notice.
func (m *Model) DismissNotice() {
	if m.closed {
		return
	}
	defer m.flush()
	m.notice = ""
}

// NewConversation starts a fresh active conversation. The controller's reset event updates the rest.
func (m *Model) NewConversation() {
	if m.closed {
		return
	}
	defer m.flush()
	m.src.NewConversation()
	m.startList()
}

// Apply reacts to a core event. Only events that change saved history refresh it, and refreshes
// coalesce, so a streaming turn costs at most one list read and one detail read in flight.
func (m *Model) Apply(ev core.Event) {
	if m.closed {
		return
	}
	defer m.flush()
	switch ev.Kind {
	case core.EvConversationReset:
		m.setCurrent(ev.Conversation)
		m.startList()
	case core.EvUserMessage, core.EvAssistantMessage, core.EvStepFinished, core.EvTurnDone:
		// Only a reset moves the active conversation: a late event of the one just left must not
		// bring it back. Without a known active conversation the first event tells.
		if m.current == "" {
			m.setCurrent(ev.Conversation)
		}
		m.startList()
		if m.selected != "" && m.selected == m.current {
			m.startDetail()
		}
	case core.EvNotice:
		// A failed background delete is reported only as a notice; the list says what came back.
		m.startList()
	}
}

func (m *Model) setCurrent(id string) {
	if id != "" && id != m.current {
		m.current = id
		m.touch(partRows | partDetail)
	}
}

func (m *Model) selectRow(id string) {
	m.selected, m.armed = id, ""
	m.epoch++
	m.detailState, m.detail, m.detailErr = DetailLoading, core.Conversation{}, ""
	m.touch(partRows | partDetail)
	m.startDetail()
}

func (m *Model) clearSelection() {
	m.selected, m.armed = "", ""
	m.epoch++
	m.detailState, m.detail, m.detailErr = DetailNone, core.Conversation{}, ""
	m.touch(partRows | partDetail)
}

// startList reads the history on a worker; while one read is out, further requests become one rerun.
func (m *Model) startList() {
	if m.closed {
		return
	}
	if m.listBusy {
		m.listDirt = true
		return
	}
	m.listBusy, m.listDirt = true, false
	src, post, gen := m.src, m.post, m.gen
	m.spawn(func() {
		rows, err := src.Conversations()
		rows = slices.Clone(rows)
		post(func() { m.listDone(gen, rows, err) })
	})
}

func (m *Model) listDone(gen int, rows []core.ConversationInfo, err error) {
	m.listBusy = false
	if m.closed {
		return
	}
	defer m.flush()
	// A reply that predates a delete, or arrives while one is pending, could show a row the user
	// just removed (or hide one that comes back); read again once the delete has answered.
	if gen != m.gen || m.pending != "" {
		m.listDirt = true
	} else {
		m.applyList(rows, err)
	}
	if m.listDirt && m.pending == "" {
		m.startList()
	}
}

func (m *Model) applyList(rows []core.ConversationInfo, err error) {
	m.listErr = ""
	if err != nil {
		m.listErr = err.Error()
	}
	switch {
	case len(rows) > 0:
		m.list = ListReady
	case err != nil:
		m.list = ListFailed
	default:
		m.list = ListEmpty
	}
	// The same list again, which is what most event-driven refreshes return, changes nothing.
	if !slices.Equal(rows, m.rows) {
		m.rows = rows
		m.touch(partRows | partDetail)
	}
	m.reconcileDeleted()
	if m.selected != "" && m.indexOf(m.selected) < 0 {
		m.clearSelection()
	}
	if m.armed != "" && m.indexOf(m.armed) < 0 {
		m.armed = ""
	}
	if m.selected == "" && !m.picked && len(rows) > 0 {
		m.selectRow(m.initialRow())
	}
}

// reconcileDeleted notices entries that were deleted and came back: the backend deletes at once
// and reports a later disk failure only as an EvNotice, then lists the entry again.
func (m *Model) reconcileDeleted() {
	kept := m.deleted[:0:0]
	for _, d := range m.deleted {
		if m.indexOf(d.id) >= 0 {
			m.notice = copybook.HistoryRestored(d.title)
			continue
		}
		kept = append(kept, d)
	}
	m.deleted = kept
}

// initialRow is the active conversation when it is listed, else the most recently updated one.
func (m *Model) initialRow() string {
	if m.current != "" && m.indexOf(m.current) >= 0 {
		return m.current
	}
	best := 0
	for i, r := range m.rows {
		if r.Updated.After(m.rows[best].Updated) {
			best = i
		}
	}
	return m.rows[best].ID
}

// startDetail loads the selected conversation. Only one load is out at a time; a selection made
// meanwhile becomes the next load, and a reply from an earlier selection is dropped, even for the
// same id: it may predate what the newer read will see.
func (m *Model) startDetail() {
	if m.closed || m.selected == "" {
		return
	}
	if m.detailBusy {
		m.detailDirt = true
		return
	}
	m.detailBusy, m.detailDirt = true, false
	src, post, id, epoch := m.src, m.post, m.selected, m.epoch
	m.spawn(func() {
		loaded, err := src.LoadConversation(id)
		loaded = clone(loaded) // the controller may share its slices; copy once, off the main thread
		post(func() { m.detailDone(epoch, loaded, err) })
	})
}

func (m *Model) detailDone(epoch int, loaded core.Conversation, err error) {
	m.detailBusy = false
	if m.closed {
		return
	}
	defer m.flush()
	if epoch == m.epoch {
		if err != nil {
			m.detailState, m.detail, m.detailErr = DetailFailed, core.Conversation{}, err.Error()
		} else {
			m.detailState, m.detail, m.detailErr = DetailReady, loaded, ""
		}
		m.touch(partDetail)
	}
	if m.detailDirt || epoch != m.epoch {
		m.startDetail()
	}
}

func (m *Model) deleteDone(id, title string, err error) {
	if m.closed {
		return
	}
	defer m.flush()
	m.pending = ""
	m.gen++ // a read that started during the delete may be out of date
	m.touch(partRows)
	if err != nil {
		m.notice = copybook.HistoryDeleteFailed(title, err.Error())
	} else {
		if i := m.indexOf(id); i >= 0 {
			m.rows = slices.Delete(slices.Clone(m.rows), i, i+1)
		}
		if len(m.rows) == 0 && m.list == ListReady {
			m.list = ListEmpty
		}
		if id == m.selected {
			m.clearSelection()
			m.picked = true // don't jump to another row after the user deleted this one
		}
		m.deleted = append(m.deleted, deletedEntry{id, title})
		if len(m.deleted) > maxDeleted {
			m.deleted = m.deleted[len(m.deleted)-maxDeleted:]
		}
	}
	m.startList() // restores a row that failed to delete, and drops one that was already gone
}

func (m *Model) indexOf(id string) int {
	return slices.IndexFunc(m.rows, func(r core.ConversationInfo) bool { return r.ID == id })
}

func (m *Model) titleOf(id string) string {
	if i := m.indexOf(id); i >= 0 {
		return m.rows[i].Title
	}
	return ""
}

func (m *Model) touch(parts uint8) { m.parts |= parts }

// flush brings the view up to date and tells the host if anything it shows changed.
func (m *Model) flush() {
	if m.sync() && !m.closed && m.notify != nil {
		m.notify()
	}
}

// sync rebuilds the view from the model's state: the rows and the detail only when marked, the
// small scalar fields every time. Slices of earlier snapshots are never written. It reports
// whether the view changed.
func (m *Model) sync() bool {
	old := m.view
	v := &m.view
	changed := m.parts != 0
	v.List, v.SelectedID, v.CurrentID = m.list, m.selected, m.current
	v.Delete = Delete{ArmedID: m.armed, PendingID: m.pending}
	v.Notice, v.ListNotice = m.notice, m.listErr
	if m.parts&partRows != 0 {
		rows := make([]Row, len(m.rows))
		for i, r := range m.rows {
			rows[i] = Row{
				ID: r.ID, Title: r.Title, Started: r.Started, Updated: r.Updated, Turns: r.Turns,
				Current: r.ID == m.current, Selected: r.ID == m.selected, Deleting: r.ID == m.pending,
			}
		}
		v.Rows = rows
	}
	if m.parts&partDetail != 0 {
		v.Detail = m.detailView()
	}
	m.parts = 0
	return changed || old.List != v.List || old.SelectedID != v.SelectedID || old.CurrentID != v.CurrentID ||
		old.Delete != v.Delete || old.Notice != v.Notice || old.ListNotice != v.ListNotice
}

func (m *Model) detailView() Detail {
	d := Detail{ID: m.selected, State: m.detailState, Err: m.detailErr}
	if m.selected == "" {
		return d
	}
	d.Archived = m.selected != m.current
	d.Title = m.titleOf(m.selected)
	if m.detailState == DetailReady {
		d.Messages = m.detail.Messages
		d.Started, d.Updated = m.detail.Started, m.detail.Updated
		if m.detail.Title != "" {
			d.Title = m.detail.Title
		}
	}
	return d
}

func clone(c core.Conversation) core.Conversation {
	if c.Messages == nil {
		return c
	}
	msgs := make([]core.Message, len(c.Messages))
	for i, msg := range c.Messages {
		if msg.Step != nil {
			s := *msg.Step
			if s.Target != nil {
				t := *s.Target
				s.Target = &t
			}
			msg.Step = &s
		}
		msgs[i] = msg
	}
	c.Messages = msgs
	return c
}
