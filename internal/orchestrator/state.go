package orchestrator

import (
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/config"
	"github.com/nathabonfim59/fazai/internal/core"
)

// titleRunes bounds a conversation title (its first request).
const titleRunes = 60

// emitLocked stamps ev with the current conversation and turn and publishes it. Nothing is
// published after Close.
func (c *Controller) emitLocked(ev core.Event) {
	if c.closed {
		return
	}
	ev.Conversation = c.conv.ID
	ev.Turn = c.turnNo
	if ev.At.IsZero() {
		ev.At = c.now()
	}
	c.bus.Publish(ev)
}

func (c *Controller) setStateLocked(s core.State, reason string) {
	c.state = s
	c.emitLocked(core.Event{Kind: core.EvState, State: s, Text: reason})
}

func (c *Controller) noticeLocked(text string) {
	c.emitLocked(core.Event{Kind: core.EvNotice, Text: text})
}

// problemLocked shows a cleanup problem as a notice, or once Close began, keeps it (once) for
// Close's error.
func (c *Controller) problemLocked(text string) {
	if !c.closed {
		c.noticeLocked(text)
		return
	}
	for _, s := range c.shutdown {
		if s == text {
			return
		}
	}
	c.shutdown = append(c.shutdown, text)
}

func (c *Controller) addMessageLocked(m core.Message) {
	m.At = c.now()
	m.Step = copyStep(m.Step)
	if c.conv.Title == "" && m.Role == core.RoleUser {
		c.conv.Title = shorten(m.Text, titleRunes)
	}
	c.conv.Messages = append(c.conv.Messages, m)
	c.conv.Updated = m.At
	c.convDirty = true
	c.saveConvLocked() // latest-wins: a busy worker writes only the newest snapshot
}

func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

func copyStep(s *core.Step) *core.Step {
	if s == nil {
		return nil
	}
	out := *s
	if s.Target != nil {
		t := *s.Target
		out.Target = &t
	}
	return &out
}

func copyApproval(a *core.Approval) *core.Approval {
	if a == nil {
		return nil
	}
	out := *a
	if a.Allowed != nil {
		v := *a.Allowed
		out.Allowed = &v
	}
	return &out
}

func copyConversation(cv core.Conversation) core.Conversation {
	out := cv
	out.Messages = make([]core.Message, len(cv.Messages))
	for i, m := range cv.Messages {
		m.Step = copyStep(m.Step)
		out.Messages[i] = m
	}
	return out
}

func newID(prefix string) string { return prefix + "-" + rand.Text() }

// newCapability is 256 random bits; rand.Text never fails (the runtime aborts first).
func newCapability() string { return rand.Text() + rand.Text() }

// Status returns a deep copy of everything the UI draws.
func (c *Controller) Status() core.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := core.Status{
		State:        c.state,
		Conversation: copyConversation(c.conv),
		Health:       c.health,
		Settings:     c.settings,
	}
	if c.pending != nil {
		st.Pending = copyApproval(&c.pending.a)
	}
	return st
}

// Subscribe returns the ordered event stream.
func (c *Controller) Subscribe() (<-chan core.Event, func()) { return c.bus.Subscribe() }

// Settings returns the current settings.
func (c *Controller) Settings() core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

// UpdateSettings validates and applies s in memory at once, then saves it in the background
// (latest wins; a failed save is a notice). Approval mode and takeover requirement apply from
// the next step; a model or effort change replaces the Claude process at the next turn, which
// gets the conversation as text-only continuity. Turning yolo on while a turn is active (from
// dictation to its end, paused or not) refuses the whole update with ErrYoloDuringTurn; leaving
// yolo is always allowed.
func (c *Controller) UpdateSettings(s core.Settings) error {
	if err := config.Validate(s); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	old := c.settings
	if c.cur != nil && s.Approvals == core.ApproveYolo && old.Approvals != core.ApproveYolo {
		return ErrYoloDuringTurn
	}
	oldAgent := agent.NormalizeKind(old.Agent)
	newAgent := agent.NormalizeKind(s.Agent)
	if newAgent != oldAgent || s.Model != old.Model || s.Effort != old.Effort {
		c.selectionGen++
		c.modelFallback = nil
	}
	c.settings = s
	c.queueLocked(&persistOp{kind: opSettings, settings: s})
	c.emitLocked(core.Event{Kind: core.EvSettings})
	if newAgent != oldAgent {
		c.hp.generation++
		if c.deps.CheckHealth != nil {
			c.health.Claude = checkingAgentHealth(newAgent)
			h := c.health
			c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
			c.probeLocked()
		}
	}
	if s.NeedTakeover && !old.NeedTakeover && !c.takeoverOKLocked() {
		// Requiring takeover now while the watcher is down stops what is acting.
		c.stopForWatcherLocked(c.takeoverTextLocked())
	}
	return nil
}

// Conversations lists the current conversation (when it has messages) and the archive in
// history order (newest first). The list is always usable: a non-nil error only reports saved conversations that
// couldn't be read at startup and are left out of it (the same as LoadErr and Run's notice).
func (c *Controller) Conversations() ([]core.ConversationInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []core.ConversationInfo{}
	add := func(cv core.Conversation) {
		if len(cv.Messages) == 0 {
			return
		}
		turns := 0
		for _, m := range cv.Messages {
			if m.Role == core.RoleUser {
				turns++
			}
		}
		out = append(out, core.ConversationInfo{ID: cv.ID, Title: cv.Title, Started: cv.Started, Updated: cv.Updated, Turns: turns})
	}
	add(c.conv)
	for _, cv := range c.history {
		add(cv)
	}
	// The archive is sorted; the current conversation goes where its time puts it (usually
	// first, but saved timestamps may lie in the future).
	sort.SliceStable(out, func(i, j int) bool { return infoBefore(out[i], out[j]) })
	if c.loadErr != nil {
		return out, fmt.Errorf("some saved conversations couldn't be read and are left out: %w", c.loadErr)
	}
	return out, nil
}

// LoadConversation returns a copy of one conversation for viewing; it does not switch to it.
func (c *Controller) LoadConversation(id string) (core.Conversation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id == c.conv.ID {
		return copyConversation(c.conv), nil
	}
	for _, cv := range c.history {
		if cv.ID == id {
			return copyConversation(cv), nil
		}
	}
	return core.Conversation{}, errors.New("no such conversation")
}

// DeleteConversation removes a conversation from history at once and from disk in the
// background, after any save of it already queued; it is never saved again. Deleting the current
// one starts a fresh conversation, which is refused while a turn runs. If the file can't be
// removed and is still readable, it comes back into history with a notice.
func (c *Controller) DeleteConversation(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return ErrClosed
	}
	if id == c.conv.ID {
		if c.cur != nil {
			return errors.New("fazai is working in this conversation; cancel it first")
		}
		c.revokeLocked()
		c.forgetLocked(id)
		c.conv.Messages = nil // nothing to archive
		c.convDirty = false
		c.resetConversationLocked()
		if c.state != core.StateIdle {
			c.setStateLocked(core.StateIdle, "")
		}
		return nil
	}
	for i, cv := range c.history {
		if cv.ID == id {
			c.history = append(c.history[:i:i], c.history[i+1:]...)
			c.forgetLocked(id)
			return nil
		}
	}
	return errors.New("no such conversation")
}

// forgetLocked tombstones id and queues the removal of its file.
func (c *Controller) forgetLocked(id string) {
	if c.deps.Store == nil {
		return
	}
	c.pq.deleted[id] = true
	c.queueLocked(&persistOp{kind: opDelete, id: id})
}

// Recheck refreshes the live takeover and browser state at once and re-runs the setup probes in
// the background; the result arrives as EvHealth. Without probes it re-publishes Health now when
// the browser refresh did not already do so.
func (c *Controller) Recheck() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.updateTakeoverLocked()
	browserChanged := c.updateBrowserLocked()
	if c.deps.CheckHealth != nil {
		c.probeLocked()
		return
	}
	if browserChanged {
		return
	}
	h := c.health
	c.emitLocked(core.Event{Kind: core.EvHealth, Health: &h})
}
