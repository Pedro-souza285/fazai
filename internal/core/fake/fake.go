// Package fake provides a scripted core.Controller for UI development and tests: it plays a
// believable turn (listening with partial words, thinking, steps with targets, an approval,
// a streamed reply) without Hex, Claude or a compositor. Run the UI with `fazai --demo`.
package fake

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Controller is a scripted core.Controller. Speed scales every delay (1 = realistic, 0 = instant).
type Controller struct {
	Speed float64

	bus      core.Bus
	mu       sync.Mutex
	state    core.State
	conv     core.Conversation
	settings core.Settings
	pending  *core.Approval
	answers  chan bool
	cancel   chan struct{}
	turn     int
	history  []core.Conversation
}

var _ core.Controller = (*Controller)(nil)

// New returns a fake with default settings and one past conversation in history.
func New() *Controller {
	now := time.Now()
	c := &Controller{Speed: 1, state: core.StateIdle, settings: core.DefaultSettings()}
	c.conv = core.Conversation{ID: "demo-1", Started: now, Updated: now}
	c.history = []core.Conversation{{
		ID: "demo-0", Title: "Open my calendar and add lunch with Ana on Friday", Started: now.Add(-2 * time.Hour), Updated: now.Add(-2 * time.Hour),
		Messages: []core.Message{
			{Role: core.RoleUser, Text: "Open my calendar and add lunch with Ana on Friday", At: now.Add(-2 * time.Hour)},
			{Role: core.RoleStep, Step: &core.Step{ID: "s1", Tool: "launch_app", Title: "Opening Calendar", Status: core.StepOK}},
			{Role: core.RoleAssistant, Text: "Added “Lunch with Ana” on Friday at 12:30.", At: now.Add(-2 * time.Hour)},
		},
	}}
	return c
}

func (c *Controller) sleep(d time.Duration) bool {
	if c.Speed <= 0 {
		return c.cancelled()
	}
	select {
	case <-time.After(time.Duration(float64(d) * c.Speed)):
		return c.cancelled()
	case <-c.cancelCh():
		return true
	}
}

func (c *Controller) cancelCh() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel == nil {
		c.cancel = make(chan struct{})
	}
	return c.cancel
}

func (c *Controller) cancelled() bool {
	select {
	case <-c.cancelCh():
		return true
	default:
		return false
	}
}

func (c *Controller) setState(s core.State, reason string) {
	c.mu.Lock()
	c.state = s
	conv, turn := c.conv.ID, c.turn
	c.mu.Unlock()
	c.bus.Publish(core.Event{Kind: core.EvState, State: s, Text: reason, Conversation: conv, Turn: turn})
}

func (c *Controller) publish(ev core.Event) {
	c.mu.Lock()
	ev.Conversation, ev.Turn = c.conv.ID, c.turn
	c.mu.Unlock()
	c.bus.Publish(ev)
}

// Listen plays the listening phase: levels and partial words.
func (c *Controller) Listen() {
	c.mu.Lock()
	if c.state.Busy() {
		c.mu.Unlock()
		return
	}
	c.cancel = make(chan struct{})
	c.turn++
	c.mu.Unlock()
	c.setState(core.StateListening, "")
	go func() {
		words := strings.Fields("open the fazai repo on github and star it")
		for i := range words {
			for j := 0; j < 4; j++ {
				c.publish(core.Event{Kind: core.EvLevel, Level: 0.3 + 0.5*float64((i+j)%3)/2})
				if c.sleep(50 * time.Millisecond) {
					return
				}
			}
			tent := ""
			if i+1 < len(words) {
				tent = words[i+1]
			}
			c.publish(core.Event{Kind: core.EvPartial, Text: strings.Join(words[:i+1], " "), Tentative: tent})
		}
	}()
}

// StopListening finishes listening and runs the scripted turn.
func (c *Controller) StopListening() {
	if c.Status().State != core.StateListening {
		return
	}
	c.setState(core.StateTranscribing, "")
	go func() {
		if c.sleep(300 * time.Millisecond) {
			return
		}
		c.run("Open the fazai repo on GitHub and star it")
	}()
}

// CancelListening discards the recording.
func (c *Controller) CancelListening() {
	if c.Status().State == core.StateListening {
		c.Cancel()
	}
}

// Submit runs the scripted turn for typed text.
func (c *Controller) Submit(text string) {
	c.mu.Lock()
	if c.state.Busy() {
		c.mu.Unlock()
		return
	}
	c.cancel = make(chan struct{})
	c.turn++
	c.mu.Unlock()
	go c.run(text)
}

func (c *Controller) addMessage(m core.Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m.At = time.Now()
	if c.conv.Title == "" && m.Role == core.RoleUser {
		c.conv.Title = m.Text
	}
	c.conv.Messages = append(c.conv.Messages, m)
	c.conv.Updated = m.At
}

func (c *Controller) run(text string) {
	start := time.Now()
	c.addMessage(core.Message{Role: core.RoleUser, Text: text})
	c.publish(core.Event{Kind: core.EvUserMessage, Text: text})
	c.setState(core.StateThinking, "")
	if c.sleep(900 * time.Millisecond) {
		return
	}
	steps := []core.Step{
		{Tool: "screenshot", Title: "Looking at the screen"},
		{Tool: "launch_app", Title: "Opening the browser", Detail: "helium"},
		{Tool: "click", Title: "Clicking the address bar", Target: &desktop.Point{X: 640, Y: 82}},
		{Tool: "type_text", Title: "Typing github.com/nathabonfim59/fazai", Detail: "github.com/nathabonfim59/fazai⏎"},
		{Tool: "click", Title: "Clicking “Star”", Target: &desktop.Point{X: 1180, Y: 250}},
	}
	for i, s := range steps {
		s.ID = fmt.Sprintf("step-%d-%d", c.turn, i)
		s.Status = core.StepRunning
		s.Start = time.Now()
		if i == len(steps)-1 && !c.approve(&s) {
			return
		}
		c.setState(core.StateActing, "")
		st := s
		c.publish(core.Event{Kind: core.EvStepStarted, Step: &st})
		if c.sleep(700 * time.Millisecond) {
			return
		}
		s.Status, s.End = core.StepOK, time.Now()
		done := s
		c.addMessage(core.Message{Role: core.RoleStep, Step: &done})
		c.publish(core.Event{Kind: core.EvStepFinished, Step: &done})
		c.setState(core.StateThinking, "")
		if c.sleep(250 * time.Millisecond) {
			return
		}
	}
	reply := "Done — fazai is starred. It now has your star next to 0 others, so you're first."
	for _, w := range strings.SplitAfter(reply, " ") {
		c.publish(core.Event{Kind: core.EvAssistantDelta, Text: w})
		if c.sleep(40 * time.Millisecond) {
			return
		}
	}
	c.addMessage(core.Message{Role: core.RoleAssistant, Text: reply})
	c.publish(core.Event{Kind: core.EvAssistantMessage, Text: reply})
	c.publish(core.Event{Kind: core.EvTurnDone, Usage: &core.Usage{Duration: time.Since(start), Steps: len(steps), Model: "claude (demo)"}})
	c.setState(core.StateDone, "")
}

func (c *Controller) approve(s *core.Step) bool {
	a := &core.Approval{ID: "ap-" + s.ID, StepID: s.ID, Title: "Star this repository?", Detail: "Click “Star” on github.com/nathabonfim59/fazai", Risk: "Changes something on your GitHub account", Expires: time.Now().Add(60 * time.Second)}
	c.mu.Lock()
	c.pending = a
	c.answers = make(chan bool, 1)
	answers := c.answers
	c.mu.Unlock()
	c.setState(core.StateWaiting, "")
	c.publish(core.Event{Kind: core.EvApprovalRequested, Approval: a})
	outcome := core.ApprovalDenied
	select {
	case allow := <-answers:
		if allow {
			outcome = core.ApprovalAllowed
		}
	case <-c.cancelCh():
		return false
	case <-time.After(60 * time.Second):
		outcome = core.ApprovalExpired
	}
	c.mu.Lock()
	c.pending = nil
	c.mu.Unlock()
	res := *a
	res.Outcome = outcome
	c.publish(core.Event{Kind: core.EvApprovalResolved, Approval: &res})
	if outcome != core.ApprovalAllowed {
		s.Status, s.Start = core.StepDenied, time.Now()
		s.End = s.Start
		c.publish(core.Event{Kind: core.EvStepFinished, Step: s})
		c.publish(core.Event{Kind: core.EvAssistantMessage, Text: "Okay, I didn't star it."})
		c.setState(core.StateDone, "")
		return false
	}
	return true
}

// Cancel stops the scripted turn.
func (c *Controller) Cancel() {
	c.mu.Lock()
	busy := c.state.Busy()
	if c.cancel != nil {
		select {
		case <-c.cancel:
		default:
			close(c.cancel)
		}
	}
	c.pending = nil
	c.mu.Unlock()
	if busy {
		c.publish(core.Event{Kind: core.EvTurnDone, Usage: &core.Usage{Cancelled: true}})
		c.setState(core.StateIdle, "cancelled")
	}
}

// Resume leaves the paused state (the demo pauses only via Pause).
func (c *Controller) Resume() {
	if c.Status().State == core.StatePaused {
		c.setState(core.StateActing, "")
	}
}

// Pause simulates the user touching the mouse (demo only).
func (c *Controller) Pause() {
	if c.Status().State.Busy() {
		c.setState(core.StatePaused, "You moved the mouse")
	}
}

// Answer resolves the pending approval.
func (c *Controller) Answer(id string, allow bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pending != nil && c.pending.ID == id && c.answers != nil {
		select {
		case c.answers <- allow:
		default:
		}
	}
}

// NewConversation starts over.
func (c *Controller) NewConversation() {
	c.Cancel()
	c.mu.Lock()
	if len(c.conv.Messages) > 0 {
		c.history = append([]core.Conversation{c.conv}, c.history...)
	}
	c.conv = core.Conversation{ID: fmt.Sprintf("demo-%d", time.Now().UnixNano()), Started: time.Now(), Updated: time.Now()}
	c.turn = 0
	id := c.conv.ID
	c.mu.Unlock()
	c.bus.Publish(core.Event{Kind: core.EvConversationReset, Conversation: id})
}

// Subscribe returns the event stream.
func (c *Controller) Subscribe() (<-chan core.Event, func()) { return c.bus.Subscribe() }

// Status returns the current state.
func (c *Controller) Status() core.Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	conv := c.conv
	conv.Messages = append([]core.Message(nil), c.conv.Messages...)
	return core.Status{State: c.state, Conversation: conv, Pending: c.pending, Settings: c.settings,
		Health: core.Health{Takeover: "Demo mode: takeover detection is off"}}
}

// Settings returns the settings.
func (c *Controller) Settings() core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

// UpdateSettings stores the settings in memory.
func (c *Controller) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	c.settings = s
	c.mu.Unlock()
	c.bus.Publish(core.Event{Kind: core.EvSettings})
	return nil
}

// Conversations lists the demo history.
func (c *Controller) Conversations() ([]core.ConversationInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := []core.ConversationInfo{}
	all := append([]core.Conversation{c.conv}, c.history...)
	for _, cv := range all {
		if len(cv.Messages) == 0 {
			continue
		}
		turns := 0
		for _, m := range cv.Messages {
			if m.Role == core.RoleUser {
				turns++
			}
		}
		out = append(out, core.ConversationInfo{ID: cv.ID, Title: cv.Title, Started: cv.Started, Updated: cv.Updated, Turns: turns})
	}
	return out, nil
}

// LoadConversation returns one conversation.
func (c *Controller) LoadConversation(id string) (core.Conversation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cv := range append([]core.Conversation{c.conv}, c.history...) {
		if cv.ID == id {
			return cv, nil
		}
	}
	return core.Conversation{}, errors.New("fake: no such conversation")
}

// DeleteConversation removes one from history.
func (c *Controller) DeleteConversation(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, cv := range c.history {
		if cv.ID == id {
			c.history = append(c.history[:i], c.history[i+1:]...)
			return nil
		}
	}
	return errors.New("fake: no such conversation")
}

// Recheck publishes the (fixed) demo health.
// ListModels answers with a fixed demo list per agent.
func (c *Controller) ListModels(agent core.AgentKind) {
	list := core.ModelList{Agent: agent}
	switch agent {
	case core.AgentCodex:
		list.Models = []core.ModelInfo{{ID: "gpt-6.3-astra", Name: "GPT-6.3 Astra", Default: true}, {ID: "gpt-6.2-sol", Name: "GPT-6.2 Sol"}}
	case core.AgentOpenCode:
		list.Models = []core.ModelInfo{{ID: "openai/gpt-6-astra", Name: "GPT-6 Astra"}, {ID: "kimi-code-plan-global/k3.1-pro", Name: "Kimi K3.1 Pro"}}
	default:
		list.Agent = core.AgentClaude
		list.Models = []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}, {ID: "sonnet", Name: "Sonnet"}, {ID: "haiku", Name: "Haiku"}}
	}
	c.bus.Publish(core.Event{Kind: core.EvModels, Models: &list})
}

func (c *Controller) Recheck() {
	h := c.Status().Health
	c.bus.Publish(core.Event{Kind: core.EvHealth, Health: &h})
}
