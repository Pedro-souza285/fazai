package hudmodel

import (
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// Actions is the subset of core.Controller used by the HUD. A *core.Controller
// adapter is unnecessary: core.Controller already satisfies this interface.
type Actions interface {
	Submit(text string)
	Answer(approvalID string, allow bool)
	Cancel()
	Resume()
}

// Key is a GTK-independent key understood by the HUD.
type Key uint8

const (
	KeyUnknown Key = iota
	KeyEnter
	KeyEscape
)

// KeyPress describes one non-repeating key press. Text is the current entry
// contents and is read only for Enter while the entry is open.
type KeyPress struct {
	Key    Key
	Text   string
	Repeat bool
}

// OpenEntry shows the text entry when no turn or approval is in progress.
func (m *Model) OpenEntry() bool {
	if m.view.State.Busy() || m.view.HasApproval {
		return false
	}
	m.view.EntryOpen = true
	m.view.Visible = true
	m.clearHold()
	m.view.Notice = ""
	m.noticeAt = noTime
	m.noticeRemaining = 0
	return true
}

// CloseEntry dismisses the entry without cancelling a turn.
func (m *Model) CloseEntry() {
	m.hide()
}

// SubmitEntry submits non-whitespace text verbatim and closes the entry.
// Empty input and submissions while busy are rejected.
func (m *Model) SubmitEntry(text string) bool {
	if !m.view.EntryOpen || m.actions == nil || m.view.State.Busy() || m.view.HasApproval || strings.TrimSpace(text) == "" {
		return false
	}
	m.view.EntryOpen = false
	m.view.Expanded = false
	m.actions.Submit(text)
	return true
}

// Answer resolves only the currently displayed, unanswered and unexpired ID.
// The pending view remains until its resolution event arrives, but Answered
// prevents duplicate input in the meantime. An allow within allowDelay of the
// question appearing is ignored.
func (m *Model) Answer(id string, allow bool) bool {
	if m.actions == nil || m.view.State != core.StateWaiting || !m.view.HasApproval || id == "" || m.view.Approval.ID != id || m.view.Approval.Answered || m.view.Approval.Expired {
		return false
	}
	if m.approvalExpired() {
		m.view.Approval.Expired = true
		return false
	}
	if allow && m.now().Sub(m.approvalAt) < allowDelay {
		return false
	}
	m.view.Approval.Answered = true
	m.actions.Answer(id, allow)
	return true
}

// Stop maps to core.Controller.Cancel for a busy turn.
func (m *Model) Stop() bool {
	if m.actions == nil || !m.view.State.Busy() {
		return false
	}
	m.actions.Cancel()
	return true
}

// Resume maps to core.Controller.Resume only while paused.
func (m *Model) Resume() bool {
	if m.actions == nil || m.view.State != core.StatePaused {
		return false
	}
	m.actions.Resume()
	return true
}

// Close hides the HUD without cancelling backend work. A later new event may
// make it visible again.
func (m *Model) Close() {
	m.hide()
}

// SetExpanded expands or collapses the assistant reply.
func (m *Model) SetExpanded(expanded bool) {
	m.view.Expanded = expanded
}

// Hover suspends result and notice deadlines. Unhovering preserves their
// remaining durations and always leaves at least 100 ms to read them.
func (m *Model) Hover(hovered bool) {
	if m.view.Hovered == hovered {
		return
	}
	m.view.Hovered = hovered
	now := m.now()
	if hovered {
		if !m.hideAt.IsZero() {
			m.holdRemaining = remaining(now, m.hideAt)
			m.hideAt = noTime
		}
		if !m.noticeAt.IsZero() {
			m.noticeRemaining = remaining(now, m.noticeAt)
			m.noticeAt = noTime
		}
		return
	}
	if !m.view.Visible {
		return
	}
	// A typed entry never expires, but a notice shown over it still does.
	if !m.view.EntryOpen && (m.view.State == core.StateDone || m.view.State == core.StateError || m.view.State == core.StateIdle) && m.holdRemaining > 0 {
		m.hideAt = now.Add(m.holdRemaining)
	}
	if m.view.Notice != "" && m.noticeRemaining > 0 {
		m.noticeAt = now.Add(m.noticeRemaining)
	}
}

func remaining(now, deadline time.Time) time.Duration {
	d := deadline.Sub(now)
	if d < minimumHold {
		return minimumHold
	}
	return d
}

// HandleKey maps entry Enter to Submit, approval Enter/Escape to Answer, and
// other Escape to Close. Entry Escape only dismisses the entry. Held or repeated
// keys are ignored so one physical press cannot resolve twice.
func (m *Model) HandleKey(press KeyPress) bool {
	if press.Repeat {
		return false
	}
	if m.view.EntryOpen {
		switch press.Key {
		case KeyEnter:
			return m.SubmitEntry(press.Text)
		case KeyEscape:
			m.CloseEntry()
			return true
		}
	}
	if m.view.HasApproval {
		switch press.Key {
		case KeyEnter:
			return m.Answer(m.view.Approval.ID, true)
		case KeyEscape:
			return m.Answer(m.view.Approval.ID, false)
		}
	}
	if press.Key == KeyEscape {
		if m.view.State.Busy() {
			return m.Stop()
		}
		m.Close()
		return true
	}
	return false
}
