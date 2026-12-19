package hudmodel_test

// These tests drive the real orchestrator.Controller (in-memory fake Claude, tools and no voice)
// and read what the HUD model would show. Everything happens through the public contracts the
// daemon wires up: Subscribe before Status, events applied in order, actions sent through the
// model back to the controller. The model is only touched from the test goroutine.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// syncClock is shared by the controller (worker goroutines) and the model (test goroutine).
type syncClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *syncClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *syncClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// agentEnv is what a scripted Claude turn can do: stream events and call fazai tools the way
// the MCP proxy would.
type agentEnv struct {
	ctx  context.Context
	text string
	emit func(agent.Event)
	call func(requestID, tool string) mcp.CallResult
}

type script func(env agentEnv) agent.Result

type scriptedAgent struct {
	opts   agent.Options
	script script
	ctl    func() *orchestrator.Controller
	inited atomic.Bool
	done   chan struct{}
	once   sync.Once
}

func (a *scriptedAgent) Turn(ctx context.Context, text string, fn func(agent.Event)) (agent.Result, error) {
	if a.inited.CompareAndSwap(false, true) {
		if err := a.opts.OnInit(agent.Init{Tools: []string{"mcp__fazai__send"}}); err != nil {
			return agent.Result{}, err
		}
	}
	env := agentEnv{ctx: ctx, text: text, emit: fn}
	env.call = func(id, tool string) mcp.CallResult {
		res, err := a.ctl().CallTool(ctx, mcp.CallParams{Name: tool, Arguments: json.RawMessage(`{}`), Session: a.opts.SessionCapability, RequestID: id})
		if err != nil {
			return mcp.CallResult{IsError: true, Content: []mcp.Content{{Type: "text", Text: err.Error()}}}
		}
		return res
	}
	return a.script(env), nil
}

func (a *scriptedAgent) Done() <-chan struct{} { return a.done }
func (a *scriptedAgent) Spent() bool {
	select {
	case <-a.done:
		return true
	default:
		return false
	}
}
func (a *scriptedAgent) Close() error { a.once.Do(func() { close(a.done) }); return nil }

// sendTools offers one consequential, non-mutating tool: it asks for approval under the default
// settings but needs no takeover watcher.
type sendTools struct{ effects *atomic.Int32 }

func (sendTools) List() []mcp.Tool { return nil }
func (sendTools) Reset()           {}
func (s sendTools) Prepare(context.Context, string, json.RawMessage) (tools.Prepared, error) {
	return tools.Prepared{
		Step:          core.Step{Tool: "send", Title: "Send message", Detail: "to Ana: running late"},
		Consequential: true,
		Run: func(context.Context) (mcp.CallResult, error) {
			s.effects.Add(1)
			return mcp.CallResult{Content: []mcp.Content{{Type: "text", Text: "sent"}}}, nil
		},
	}, nil
}

type rig struct {
	ctl     *orchestrator.Controller
	model   *hudmodel.Model
	events  <-chan core.Event
	clock   *syncClock
	effects *atomic.Int32
}

// newRig wires a controller the way the daemon does: subscribe first, then read Status, then
// seed the model from it.
func newRig(t *testing.T, s script) *rig {
	t.Helper()
	r := &rig{clock: &syncClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}, effects: new(atomic.Int32)}
	ctl, err := orchestrator.New(context.Background(), orchestrator.Dependencies{
		NewAgent: func(_ context.Context, o agent.Options) (orchestrator.AgentSession, error) {
			return &scriptedAgent{opts: o, script: s, ctl: func() *orchestrator.Controller { return r.ctl }, done: make(chan struct{})}, nil
		},
		StartVoice: func(context.Context, string) (orchestrator.Dictation, error) {
			return nil, errors.New("no voice in this test")
		},
		Tools: sendTools{effects: r.effects},
		Now:   r.clock.Now,
	}, core.DefaultSettings())
	if err != nil {
		t.Fatal(err)
	}
	r.ctl = ctl
	t.Cleanup(func() {
		if err := ctl.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	events, stop := ctl.Subscribe()
	t.Cleanup(stop)
	r.events = events
	r.model = hudmodel.New(ctl.Status(), ctl, r.clock.Now)
	return r
}

func (r *rig) until(t *testing.T, goal func(hudmodel.View) bool) hudmodel.View {
	t.Helper()
	driveFake(t, r.model, r.events, goal)
	return r.model.View()
}

func (r *rig) ask(t *testing.T, text string) {
	t.Helper()
	if !r.model.OpenEntry() || !r.model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter, Text: text}) {
		t.Fatalf("entry rejected %q; view = %#v", text, r.model.View())
	}
}

func TestControllerTypedTurnDeltasThenFinalMessage(t *testing.T) {
	gate := make(chan struct{})
	r := newRig(t, func(env agentEnv) agent.Result {
		env.emit(agent.Delta{Text: "Hel"})
		env.emit(agent.Delta{Text: "lo "})
		select {
		case <-gate:
		case <-env.ctx.Done():
			return agent.Result{Cancelled: true}
		}
		env.emit(agent.AssistantText{ID: "m1", Text: "Hello, there."})
		return agent.Result{Model: "fake-model"}
	})
	first := r.model.View().Conversation

	r.ask(t, "say hi")
	view := r.until(t, func(v hudmodel.View) bool { return v.AssistantMessage == "Hello " })
	if view.State != core.StateThinking || view.AssistantComplete || view.UserMessage != "say hi" || view.HasUsage {
		t.Fatalf("streaming view = %#v", view)
	}
	if !view.Visible || view.EntryOpen || view.Turn != 1 || view.Conversation != first {
		t.Fatalf("streaming identity/visibility = %#v", view)
	}

	close(gate)
	view = r.until(t, func(v hudmodel.View) bool { return v.State == core.StateDone })
	if view.AssistantMessage != "Hello, there." || !view.AssistantComplete {
		t.Fatalf("final message did not replace the deltas: %#v", view)
	}
	if !view.HasUsage || view.Usage.Cancelled || !view.Visible || view.HasApproval {
		t.Fatalf("done view = %#v", view)
	}

	r.clock.Advance(4499 * time.Millisecond) // 4 s + 2 words * 250 ms
	r.model.Tick()
	if !r.model.View().Visible {
		t.Fatal("done reply hid before its hold")
	}
	r.clock.Advance(time.Millisecond)
	r.model.Tick()
	if r.model.View().Visible {
		t.Fatal("done reply stayed past its hold")
	}
}

func TestControllerCancelThenConversationReset(t *testing.T) {
	r := newRig(t, func(env agentEnv) agent.Result {
		if env.text == "work forever" {
			<-env.ctx.Done()
			return agent.Result{Cancelled: true}
		}
		env.emit(agent.AssistantText{ID: "m2", Text: "ok"})
		return agent.Result{}
	})

	r.ask(t, "work forever")
	view := r.until(t, func(v hudmodel.View) bool { return v.State == core.StateThinking })
	old := view.Conversation
	if view.UserMessage != "work forever" || view.Turn != 1 {
		t.Fatalf("working view = %#v", view)
	}
	if !r.model.Stop() {
		t.Fatal("stop rejected while thinking")
	}
	view = r.until(t, func(v hudmodel.View) bool { return v.State == core.StateIdle && !v.Visible })
	if !view.HasUsage || !view.Usage.Cancelled || view.Reason != "cancelled" || view.HasApproval {
		t.Fatalf("cancelled view = %#v", view)
	}

	r.ctl.NewConversation()
	view = r.until(t, func(v hudmodel.View) bool { return v.Conversation != old })
	if view.Conversation != r.ctl.Status().Conversation.ID || view.Turn != 0 || view.UserMessage != "" || view.HasUsage {
		t.Fatalf("reset view = %#v", view)
	}

	// Turn numbers restart with the conversation: the new turn 1 must not look stale.
	r.ask(t, "again")
	view = r.until(t, func(v hudmodel.View) bool { return v.State == core.StateDone })
	if view.Conversation == old || view.Turn != 1 || view.UserMessage != "again" || view.AssistantMessage != "ok" {
		t.Fatalf("post-reset turn view = %#v", view)
	}
}

func TestControllerApprovalThroughToolCall(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     hudmodel.Key
		status  core.StepStatus
		effects int32
		errored bool
		reply   string
	}{
		{"allow", hudmodel.KeyEnter, core.StepOK, 1, false, "Sent."},
		{"deny", hudmodel.KeyEscape, core.StepDenied, 0, true, "Okay, I didn't send it."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := make(chan mcp.CallResult, 1)
			r := newRig(t, func(env agentEnv) agent.Result {
				res := env.call("req-1", "send")
				results <- res
				env.emit(agent.AssistantText{ID: "m1", Text: tc.reply})
				return agent.Result{}
			})

			r.ask(t, "tell Ana I'm late")
			view := r.until(t, func(v hudmodel.View) bool { return v.HasApproval })
			if view.State != core.StateWaiting || view.Approval.Title != "Allow this action?" ||
				view.Approval.Detail != "to Ana: running late" || view.Approval.ID == "" || view.Approval.StepID == "" {
				t.Fatalf("approval view = %#v", view)
			}
			if !view.HasDeadline || !view.NextDeadline.Equal(view.Approval.Expires) {
				t.Fatalf("approval deadline = %v/%v, want expiry %v", view.HasDeadline, view.NextDeadline, view.Approval.Expires)
			}

			// Waiting never times out to a result: only the controller resolves an approval.
			r.clock.Advance(30 * time.Second)
			r.model.Tick()
			if view := r.model.View(); !view.Visible || !view.HasApproval || view.Approval.Expired {
				t.Fatalf("waiting view after 30s = %#v", view)
			}

			if !r.model.HandleKey(hudmodel.KeyPress{Key: tc.key}) {
				t.Fatal("approval key was not accepted")
			}
			view = r.until(t, func(v hudmodel.View) bool { return v.State == core.StateDone })
			if view.HasApproval || view.Step.ID == "" {
				t.Fatalf("done view kept approval or lost the step: %#v", view)
			}
			if view.Step.Status != tc.status || view.Step.Title != "Send message" || view.StepCount != 1 {
				t.Fatalf("step view = %#v", view)
			}
			if view.AssistantMessage != tc.reply || !view.AssistantComplete || view.UserMessage != "tell Ana I'm late" {
				t.Fatalf("reply view = %#v", view)
			}
			res := <-results
			if res.IsError != tc.errored || r.effects.Load() != tc.effects {
				t.Fatalf("tool result = %+v, effects = %d", res, r.effects.Load())
			}
		})
	}
}
