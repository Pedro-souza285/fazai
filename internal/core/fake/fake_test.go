package fake

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// TestScriptedTurn checks the event grammar every Controller must follow, as the UI relies on it:
// listening → partials → user message → thinking → steps → approval → reply → turn done → done.
func TestScriptedTurn(t *testing.T) {
	c := New()
	c.Speed = 0
	ch, stop := c.Subscribe()
	defer stop()
	c.Listen()
	time.Sleep(20 * time.Millisecond)
	c.StopListening()
	seen := map[core.EventKind]int{}
	var states []core.State
	timeout := time.After(5 * time.Second)
	for {
		select {
		case ev := <-ch:
			seen[ev.Kind]++
			if ev.Kind == core.EvState {
				states = append(states, ev.State)
			}
			if ev.Kind == core.EvApprovalRequested {
				c.Answer(ev.Approval.ID, true)
			}
			if ev.Kind == core.EvState && ev.State == core.StateDone {
				for _, k := range []core.EventKind{core.EvPartial, core.EvUserMessage, core.EvStepStarted, core.EvStepFinished, core.EvApprovalRequested, core.EvApprovalResolved, core.EvAssistantMessage, core.EvTurnDone} {
					if seen[k] == 0 {
						t.Errorf("no %s event", k)
					}
				}
				if states[0] != core.StateListening {
					t.Errorf("first state %s", states[0])
				}
				if len(c.Status().Conversation.Messages) < 3 {
					t.Error("conversation not recorded")
				}
				return
			}
		case <-timeout:
			t.Fatalf("turn did not finish; states %v", states)
		}
	}
}
