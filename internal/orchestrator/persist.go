package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"

	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
)

// Store persists settings and conversation history (text and step summaries only). The
// controller reads it once in New, before anything else can use it, and afterwards calls it
// only from its single persistence worker, one call at a time and never with its mutex held, so
// an implementation need not be safe for concurrent use (config.Store is not).
type Store interface {
	ListConversations() ([]core.ConversationInfo, error)
	LoadConversation(id string) (core.Conversation, error)
	SaveConversation(core.Conversation) error
	DeleteConversation(id string) error
	SaveSettings(core.Settings) error
}

var _ Store = (*config.Store)(nil)

type opKind int

const (
	opSettings opKind = iota + 1
	opSave
	opDelete
)

// persistOp is one queued write. Values are copies taken under mu, so the worker never shares
// memory with the controller.
type persistOp struct {
	kind     opKind
	id       string
	conv     core.Conversation
	settings core.Settings
}

// persistQueue orders every write: one worker drains it front to back, so a delete always runs
// after any save of the same conversation that was queued or in flight before it. Settings and
// a conversation's saves are latest-wins: a newer value replaces the queued one in place.
type persistQueue struct {
	ops      []*persistOp
	inflight *persistOp
	running  bool            // a worker is draining ops
	deleted  map[string]bool // ids deleted this run: never saved again (no resurrection)
	// unresolved holds the failure of every write that has not succeeded since: one per
	// settings, per conversation save and per conversation delete. A notice is shown when an
	// entry is new or its message changed (for a delete, every time); Close reports what is left.
	unresolved map[failKey]string
}

// failKey names what a write was about: the settings (id "") or one conversation.
type failKey struct {
	kind opKind
	id   string
}

func newPersistQueue() persistQueue {
	return persistQueue{deleted: map[string]bool{}, unresolved: map[failKey]string{}}
}

// unresolvedErrs lists the failures still standing, in a stable order, naming the conversation
// (the notices didn't need to: they came right after the action).
func (q *persistQueue) unresolvedErrs() []error {
	keys := make([]failKey, 0, len(q.unresolved))
	for k := range q.unresolved {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].kind != keys[j].kind {
			return keys[i].kind < keys[j].kind
		}
		return keys[i].id < keys[j].id
	})
	errs := make([]error, 0, len(keys))
	for _, k := range keys {
		msg := q.unresolved[k]
		if k.id != "" {
			msg = "conversation " + k.id + ": " + msg
		}
		errs = append(errs, errors.New(msg))
	}
	return errs
}

func (q *persistQueue) unfinished() int {
	n := len(q.ops)
	if q.inflight != nil {
		n++
	}
	return n
}

// loadHistory reads every saved conversation. A file that can't be read is left out and its
// problem returned, so one bad file never hides the rest.
func loadHistory(st Store) ([]core.Conversation, error) {
	infos, err := st.ListConversations()
	var problems []error
	if err != nil {
		problems = append(problems, err)
	}
	var out []core.Conversation
	for _, in := range infos {
		cv, err := st.LoadConversation(in.ID)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		out = append(out, cv)
	}
	sort.SliceStable(out, func(i, j int) bool { return sortsBefore(out[i], out[j]) })
	return out, errors.Join(problems...)
}

// sortsBefore is the history order, the same as config's: newest Updated (or Started) first,
// then id. Saved timestamps can be anything (a clock change, a copied file), so every insertion
// goes through it instead of assuming the newest conversation is the one just archived.
func sortsBefore(a, b core.Conversation) bool {
	return infoBefore(core.ConversationInfo{ID: a.ID, Started: a.Started, Updated: a.Updated},
		core.ConversationInfo{ID: b.ID, Started: b.Started, Updated: b.Updated})
}

func infoBefore(a, b core.ConversationInfo) bool {
	at, bt := a.Updated, b.Updated
	if at.IsZero() {
		at = a.Started
	}
	if bt.IsZero() {
		bt = b.Started
	}
	if !at.Equal(bt) {
		return at.After(bt)
	}
	return a.ID < b.ID
}

// leafErrors flattens joined errors so a notice can name the first and count the rest.
func leafErrors(err error) []error {
	if err == nil {
		return nil
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, e := range j.Unwrap() {
			out = append(out, leafErrors(e)...)
		}
		return out
	}
	return []error{err}
}

func loadNotice(err error) string {
	errs := leafErrors(err)
	if len(errs) == 0 {
		return ""
	}
	msg := "Some saved conversations couldn't be read, so they're left out of history: " + errs[0].Error()
	if n := len(errs) - 1; n == 1 {
		msg += " (and 1 more problem)"
	} else if n > 1 {
		msg += fmt.Sprintf(" (and %d more problems)", n)
	}
	return msg
}

// LoadErr reports the saved conversations New couldn't read (nil when all loaded), for the
// daemon's log; Run also shows it as a notice.
func (c *Controller) LoadErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadErr
}

// saveConvLocked queues the active conversation when it changed. A conversation without
// messages is never written, and without a store nothing is copied.
func (c *Controller) saveConvLocked() {
	if !c.convDirty {
		return
	}
	c.convDirty = false
	if len(c.conv.Messages) == 0 || c.deps.Store == nil {
		return
	}
	c.queueLocked(&persistOp{kind: opSave, id: c.conv.ID, conv: copyConversation(c.conv)})
}

// queueLocked adds op and makes sure a worker drains the queue. Nothing is queued without a
// store.
func (c *Controller) queueLocked(op *persistOp) {
	if c.deps.Store == nil {
		return
	}
	q := &c.pq
	switch op.kind {
	case opSettings:
		for _, o := range q.ops {
			if o.kind == opSettings {
				o.settings = op.settings
				return
			}
		}
	case opSave:
		if q.deleted[op.id] {
			return
		}
		for _, o := range q.ops {
			if o.kind == opSave && o.id == op.id {
				o.conv = op.conv
				return
			}
		}
	case opDelete:
		kept := q.ops[:0]
		for _, o := range q.ops {
			if o.kind != opSave || o.id != op.id {
				kept = append(kept, o)
			}
		}
		clear(q.ops[len(kept):])
		q.ops = kept
	}
	q.ops = append(q.ops, op)
	if !q.running && c.spawnLocked(c.persistLoop) {
		q.running = true
	}
}

// persistLoop drains the queue one write at a time. It keeps going after Close began, which
// waits for it a bounded time, so the last state reaches disk.
func (c *Controller) persistLoop() {
	st := c.deps.Store
	for {
		c.mu.Lock()
		q := &c.pq
		if len(q.ops) == 0 {
			q.running = false
			c.mu.Unlock()
			return
		}
		op := q.ops[0]
		q.ops[0] = nil
		q.ops = q.ops[1:]
		q.inflight = op
		c.mu.Unlock()

		var (
			err    error
			onDisk *core.Conversation // a failed delete's file, when it is still readable
			gone   bool               // a failed delete's file is no longer there
		)
		switch op.kind {
		case opSettings:
			err = st.SaveSettings(op.settings)
		case opSave:
			err = st.SaveConversation(op.conv)
		case opDelete:
			err = st.DeleteConversation(op.id)
			if err != nil {
				// Find out what is actually on disk before deciding what history shows.
				cv, lerr := st.LoadConversation(op.id)
				switch {
				case lerr == nil:
					onDisk = &cv
				case errors.Is(lerr, fs.ErrNotExist):
					gone = true
				}
			}
		}

		c.mu.Lock()
		q.inflight = nil
		c.persistDoneLocked(op, err, onDisk, gone)
		c.mu.Unlock()
	}
}

func (c *Controller) persistDoneLocked(op *persistOp, err error, onDisk *core.Conversation, gone bool) {
	q := &c.pq
	key := failKey{kind: op.kind, id: op.id}
	if err == nil {
		delete(q.unresolved, key)
		if op.kind == opDelete {
			// Gone from disk: a failed save of it no longer matters.
			delete(q.unresolved, failKey{kind: opSave, id: op.id})
		}
		return
	}
	var msg string
	switch op.kind {
	case opSettings:
		msg = "Couldn't save your settings, so they last only until fazai restarts: " + err.Error()
	case opSave:
		msg = "Couldn't save this conversation to history: " + err.Error()
	case opDelete:
		switch {
		case onDisk != nil:
			// Still there: show it again rather than pretend, and let a later delete retry.
			delete(q.deleted, op.id)
			c.restoreLocked(*onDisk)
			msg = "Couldn't delete the conversation, so it's back in history: " + err.Error()
		case gone:
			// The file is gone, so history stays without it and nothing retries; but its
			// directory sync failed, so the removal may not survive a crash. That durability
			// doubt stands until Close reports it.
			delete(q.unresolved, failKey{kind: opSave, id: op.id})
			msg = "The conversation was deleted, but fazai couldn't confirm it on disk: " + err.Error()
		default:
			msg = "Couldn't delete the conversation and can't read it back; check the history folder: " + err.Error()
		}
	}
	if op.kind != opDelete && q.unresolved[key] == msg {
		return // the same fault again: already shown (each delete is the user's own action, so it always answers)
	}
	q.unresolved[key] = msg
	c.noticeLocked(msg) // dropped after Close, which reports unresolved instead
}

// restoreLocked puts a conversation back into the archive in history order, unless it is
// already listed or is the active one.
func (c *Controller) restoreLocked(cv core.Conversation) {
	if cv.ID == c.conv.ID {
		return
	}
	for _, h := range c.history {
		if h.ID == cv.ID {
			return
		}
	}
	c.archiveLocked(copyConversation(cv))
}

// archiveLocked inserts cv (already a private copy) into the archive in history order. The
// archive is always sorted (loadHistory sorts it and every insertion comes through here), so a
// binary search finds the place.
func (c *Controller) archiveLocked(cv core.Conversation) {
	i := sort.Search(len(c.history), func(i int) bool { return !sortsBefore(c.history[i], cv) })
	c.history = append(c.history, core.Conversation{})
	copy(c.history[i+1:], c.history[i:])
	c.history[i] = cv
}
