package hudmodel

import (
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	resultHold  = 8 * time.Second
	minimumHold = 100 * time.Millisecond
)

var noTime time.Time

// Model owns the current turn, pending approval and visibility deadlines. It is
// not safe for concurrent use; confine it to the GTK main thread.
type Model struct {
	actions Actions
	now     func() time.Time
	view    View

	hideAt          time.Time
	noticeAt        time.Time
	holdRemaining   time.Duration
	noticeRemaining time.Duration
	catchupPending  bool

	userSeen       bool
	assistantFinal bool
	assistant      strings.Builder
	seenSteps      map[string]struct{}
	seenApprovals  map[string]struct{}
}

// New seeds a model from Status. A nil now uses time.Now; tests should inject a
// clock. A nil Actions makes the model view-only and rejects controller actions.
func New(status core.Status, actions Actions, now func() time.Time) *Model {
	if now == nil {
		now = time.Now
	}
	m := &Model{actions: actions, now: now}
	m.view.Health = status.Health
	m.resetConversation(status.Conversation.ID)
	m.view.State = status.State
	m.seedMessages(status.Conversation.Messages, status.State != core.StateListening && status.State != core.StateTranscribing)
	if status.Pending != nil && status.Pending.ID != "" {
		m.setApproval(*status.Pending)
		m.rememberApproval(status.Pending.ID)
		m.catchupPending = status.State == core.StateWaiting
		m.view.Visible = true
	}
	if status.State != core.StateIdle {
		m.view.Visible = true
	}
	if status.State == core.StateDone || status.State == core.StateError {
		m.armHold(resultHold)
	}
	return m
}

// View returns the current snapshot, including the earliest deadline needed by
// the host. It contains no pointers or slices that could mutate the model.
func (m *Model) View() View {
	v := m.view
	for _, deadline := range []time.Time{m.hideAt, m.noticeAt, m.approvalDeadline()} {
		if deadline.IsZero() {
			continue
		}
		if !v.HasDeadline || deadline.Before(v.NextDeadline) {
			v.NextDeadline = deadline
			v.HasDeadline = true
		}
	}
	return v
}

// Tick applies injected-time expiry. Expiring an approval only disables local
// answers; the controller remains responsible for its resolution event.
func (m *Model) Tick() bool {
	before := m.View()
	now := m.now()
	if m.view.HasApproval && m.approvalExpired() {
		m.view.Approval.Expired = true
	}
	if !m.noticeAt.IsZero() && !now.Before(m.noticeAt) && !m.view.Hovered {
		m.view.Notice = ""
		m.noticeAt = noTime
		m.noticeRemaining = 0
	}
	if !m.hideAt.IsZero() && !now.Before(m.hideAt) && !m.view.Hovered {
		m.hide()
	}
	return before != m.View()
}

// Apply reduces one event. Events from older conversations or turns are
// ignored. A newer turn starts on its first event, including state-before-step.
func (m *Model) Apply(ev core.Event) {
	if ev.Kind == core.EvConversationReset {
		m.resetConversation(ev.Conversation)
		return
	}
	if ev.Kind == core.EvHealth {
		if ev.Health != nil {
			m.view.Health = *ev.Health
		}
		return
	}
	if !m.acceptIdentity(ev) {
		return
	}

	switch ev.Kind {
	case core.EvState:
		m.applyState(ev.State, ev.Text)
	case core.EvLevel:
		m.view.Level = ev.Level
	case core.EvPartial:
		if m.view.State == core.StateIdle || m.view.State == core.StateDone || m.view.State == core.StateError {
			return
		}
		m.view.Stable = ev.Text
		m.view.Tentative = ev.Tentative
		m.view.Visible = true
	case core.EvUserMessage:
		if m.userSeen {
			return
		}
		m.userSeen = true
		m.view.UserMessage = ev.Text
		m.view.Visible = true
		m.view.EntryOpen = false
		m.clearHold()
	case core.EvAssistantDelta:
		if m.assistantFinal || m.view.State == core.StateIdle || m.view.State == core.StateDone || m.view.State == core.StateError {
			return
		}
		m.assistant.WriteString(ev.Text)
		m.view.AssistantMessage = m.assistant.String()
		m.view.Visible = true
	case core.EvAssistantMessage:
		m.assistant.Reset()
		m.view.AssistantMessage = ev.Text
		m.view.AssistantComplete = true
		m.assistantFinal = true
		m.view.Visible = true
	case core.EvStepStarted:
		if ev.Step == nil || !m.rememberStep(ev.Step.ID) {
			return
		}
		m.view.Step = makeStep(*ev.Step)
		m.view.HasStep = true
		m.view.StepCount++
		m.view.Visible = true
	case core.EvStepFinished:
		if ev.Step == nil {
			return
		}
		if m.rememberStep(ev.Step.ID) {
			m.view.StepCount++
		}
		if !m.view.HasStep || m.view.Step.ID == ev.Step.ID || ev.Step.Status == core.StepDenied {
			m.view.Step = makeStep(*ev.Step)
			m.view.HasStep = true
		}
		m.view.Visible = true
	case core.EvApprovalRequested:
		if m.view.State != core.StateWaiting || ev.Approval == nil || ev.Approval.ID == "" || !m.rememberApproval(ev.Approval.ID) {
			return
		}
		m.setApproval(*ev.Approval)
		m.view.Visible = true
	case core.EvApprovalResolved:
		if ev.Approval == nil || !m.view.HasApproval || m.view.Approval.ID != ev.Approval.ID {
			return
		}
		m.view.HasApproval = false
		m.view.Approval = Approval{}
	case core.EvNotice:
		if m.view.Notice == ev.Text && m.view.Visible {
			return
		}
		m.view.Notice = ev.Text
		m.view.Visible = true
		m.noticeRemaining = resultHold
		if m.view.Hovered {
			m.noticeAt = noTime
		} else {
			m.noticeAt = m.now().Add(resultHold)
		}
		if m.view.State == core.StateIdle {
			m.armHold(resultHold)
		}
	case core.EvError:
		if m.view.State == core.StateError && m.view.Error == ev.Text && m.view.Visible {
			return
		}
		m.view.State = core.StateError
		m.view.Error = ev.Text
		m.view.HasApproval = false
		m.view.Approval = Approval{}
		m.view.Visible = true
		m.armHold(resultHold)
	case core.EvTurnDone:
		if ev.Usage != nil {
			m.view.Usage = *ev.Usage
			m.view.HasUsage = true
		}
	}
}

func (m *Model) applyState(state core.State, reason string) {
	if m.view.State == state && m.view.Reason == reason {
		return
	}
	m.view.State = state
	m.view.Reason = reason
	m.clearHold()
	switch state {
	case core.StateIdle:
		m.view.HasApproval = false
		m.view.Approval = Approval{}
		m.view.Stable = ""
		m.view.Tentative = ""
		m.hide()
	case core.StateDone:
		m.view.HasApproval = false
		m.view.Approval = Approval{}
		m.view.Visible = true
		m.armHold(resultHold)
	case core.StateError:
		m.view.HasApproval = false
		m.view.Approval = Approval{}
		m.view.Visible = true
		m.armHold(resultHold)
	default:
		m.view.Error = ""
		m.view.Visible = true
	}
}

func (m *Model) acceptIdentity(ev core.Event) bool {
	if ev.Conversation != "" {
		if m.view.Conversation != "" && ev.Conversation != m.view.Conversation {
			return false
		}
		m.view.Conversation = ev.Conversation
	}
	if ev.Turn < 0 || (ev.Turn != 0 && ev.Turn < m.view.Turn) {
		return false
	}
	if ev.Turn > m.view.Turn {
		m.beginTurn(ev.Turn)
	}
	return true
}

func (m *Model) resetConversation(id string) {
	health := m.view.Health
	actions, now := m.actions, m.now
	*m = Model{actions: actions, now: now, view: View{State: core.StateIdle, Conversation: id, Health: health}}
}

func (m *Model) beginTurn(turn int) {
	conversation, health := m.view.Conversation, m.view.Health
	approval, hasApproval := m.view.Approval, m.view.HasApproval
	preservePending := m.catchupPending && hasApproval && m.view.State == core.StateWaiting
	m.catchupPending = false
	m.view = View{Visible: true, State: core.StateIdle, Conversation: conversation, Turn: turn, Health: health}
	if preservePending {
		m.view.Approval = approval
		m.view.HasApproval = true
	}
	m.assistant.Reset()
	m.hideAt = noTime
	m.noticeAt = noTime
	m.holdRemaining = 0
	m.noticeRemaining = 0
	m.userSeen = false
	m.assistantFinal = false
	m.seenSteps = nil
	m.seenApprovals = nil
	if preservePending {
		m.rememberApproval(approval.ID)
	}
}

func (m *Model) seedMessages(messages []core.Message, includeCurrent bool) {
	lastUser := -1
	turn := 0
	for i, message := range messages {
		if message.Role == core.RoleUser {
			turn++
			lastUser = i
		}
	}
	m.view.Turn = turn
	if lastUser < 0 || !includeCurrent {
		return
	}
	m.userSeen = true
	m.view.UserMessage = messages[lastUser].Text
	for _, message := range messages[lastUser+1:] {
		switch message.Role {
		case core.RoleAssistant:
			m.view.AssistantMessage = message.Text
			m.view.AssistantComplete = true
			m.assistantFinal = true
		case core.RoleStep:
			if message.Step != nil && m.rememberStep(message.Step.ID) {
				m.view.StepCount++
				m.view.Step = makeStep(*message.Step)
				m.view.HasStep = true
			}
		}
	}
}

func (m *Model) setApproval(approval core.Approval) {
	m.view.Approval = Approval{
		ID: approval.ID, StepID: approval.StepID, Title: approval.Title,
		Detail: approval.Detail, Risk: approval.Risk, Expires: approval.Expires,
		Expired: approval.Expired,
	}
	m.view.HasApproval = true
	m.clearHold()
}

func (m *Model) approvalExpired() bool {
	return m.view.HasApproval && !m.view.Approval.Expires.IsZero() && !m.now().Before(m.view.Approval.Expires)
}

func (m *Model) approvalDeadline() time.Time {
	if !m.view.HasApproval || m.view.Approval.Expired {
		return noTime
	}
	return m.view.Approval.Expires
}

func (m *Model) rememberStep(id string) bool {
	if id == "" {
		return true
	}
	if _, found := m.seenSteps[id]; found {
		return false
	}
	if m.seenSteps == nil {
		m.seenSteps = map[string]struct{}{}
	}
	m.seenSteps[id] = struct{}{}
	return true
}

func (m *Model) rememberApproval(id string) bool {
	if id == "" {
		return true
	}
	if _, found := m.seenApprovals[id]; found {
		return false
	}
	if m.seenApprovals == nil {
		m.seenApprovals = map[string]struct{}{}
	}
	m.seenApprovals[id] = struct{}{}
	return true
}

func (m *Model) armHold(duration time.Duration) {
	m.holdRemaining = duration
	if m.view.Hovered {
		m.hideAt = noTime
		return
	}
	m.hideAt = m.now().Add(duration)
}

func (m *Model) clearHold() {
	m.hideAt = noTime
	m.holdRemaining = 0
}

func (m *Model) hide() {
	m.view.Visible = false
	m.view.EntryOpen = false
	m.view.Expanded = false
	m.view.Hovered = false
	m.clearHold()
	m.noticeAt = noTime
	m.noticeRemaining = 0
}

func makeStep(step core.Step) Step {
	return Step{ID: step.ID, Tool: step.Tool, Title: step.Title, Detail: step.Detail, Status: step.Status, Error: step.Error}
}
