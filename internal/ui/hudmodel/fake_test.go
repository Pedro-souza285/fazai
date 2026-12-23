package hudmodel_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

func driveFake(t *testing.T, m *hudmodel.Model, events <-chan core.Event, until func(hudmodel.View) bool) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for !until(m.View()) {
		select {
		case event, ok := <-events:
			if !ok {
				t.Fatal("fake event stream closed")
			}
			m.Apply(event)
		case <-timer.C:
			t.Fatalf("fake turn did not reach goal; view = %#v", m.View())
		}
	}
}

func TestFakeVoiceTurnAllow(t *testing.T) {
	controller := fake.New()
	controller.Speed = 0
	clock := newClock()
	model := hudmodel.New(controller.Status(), controller, clock.Now)
	events, stop := controller.Subscribe()
	defer stop()

	controller.Listen()
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.Tentative == "star" })
	if view := model.View(); view.Stable != "open the fazai repo on github and" || view.State != core.StateListening {
		t.Fatalf("partial view = %#v", view)
	}
	controller.StopListening()
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.HasApproval })
	clock.Advance(time.Second)
	if !model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter}) || !model.View().Approval.Answered {
		t.Fatal("approval Enter did not answer")
	}
	if model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter}) {
		t.Fatal("second Enter re-answered approval")
	}
	const reply = "Done — fazai is starred. It now has your star next to 0 others, so you're first."
	driveFake(t, model, events, func(view hudmodel.View) bool {
		return view.AssistantMessage == "Done — fazai is starred. It now has your "
	})
	if model.View().AssistantComplete {
		t.Fatal("accumulated deltas marked the reply complete")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.AssistantComplete })
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.State == core.StateDone })
	view := model.View()
	if view.AssistantMessage != reply || view.StepCount != 5 {
		t.Fatalf("allow turn view = %#v", view)
	}
	if !view.Visible || view.HasApproval || !view.HasUsage {
		t.Fatalf("completed allow view = %#v", view)
	}

	model.Hover(true)
	clock.Advance(9 * time.Second)
	model.Tick()
	if !model.View().Visible {
		t.Fatal("hovered done reply expired")
	}
	model.Hover(false)
	// The hover froze the whole dwell: 4 s + 250 ms for each of the 17 words.
	dwell := dwellFor(len(strings.Fields(reply)))
	if dwell != 8250*time.Millisecond {
		t.Fatalf("reply dwell = %v", dwell)
	}
	clock.Advance(dwell - time.Nanosecond)
	model.Tick()
	if !model.View().Visible {
		t.Fatal("unhovered done reply expired early")
	}
	clock.Advance(time.Nanosecond)
	model.Tick()
	if model.View().Visible {
		t.Fatal("unhovered done reply did not expire")
	}
}

func TestFakeTypedTurnDenyWithoutStartOrTurnDone(t *testing.T) {
	controller := fake.New()
	controller.Speed = 0
	clock := newClock()
	model := hudmodel.New(controller.Status(), controller, clock.Now)
	events, stop := controller.Subscribe()
	defer stop()

	if !model.OpenEntry() {
		t.Fatal("entry did not open")
	}
	if model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter, Text: " \t\n"}) {
		t.Fatal("empty entry submitted")
	}
	if model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter, Text: "do not star", Repeat: true}) {
		t.Fatal("repeated Enter submitted")
	}
	if !model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEnter, Text: "do not star"}) {
		t.Fatal("typed Enter did not submit")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.HasApproval })
	if model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEscape, Repeat: true}) {
		t.Fatal("repeated Escape answered")
	}
	if !model.HandleKey(hudmodel.KeyPress{Key: hudmodel.KeyEscape}) {
		t.Fatal("approval Escape did not deny")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.State == core.StateDone })
	view := model.View()
	if view.Step.Status != core.StepDenied || !view.AssistantComplete || view.AssistantMessage != "Okay, I didn't star it." {
		t.Fatalf("deny turn view = %#v", view)
	}
	if view.HasUsage {
		t.Fatal("denial unexpectedly required TurnDone")
	}
	if view.HasApproval || !view.Visible {
		t.Fatalf("denial terminal view = %#v", view)
	}
}

func TestFakeTakeoverPauseThenCancel(t *testing.T) {
	controller := fake.New()
	controller.Speed = 0
	model := hudmodel.New(controller.Status(), controller, newClock().Now)
	events, stop := controller.Subscribe()
	defer stop()

	model.OpenEntry()
	if !model.SubmitEntry("stop at the pause") {
		t.Fatal("typed submission rejected")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.HasApproval })
	controller.Pause()
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.State == core.StatePaused })
	if view := model.View(); view.Reason != "You moved the mouse" || !view.HasApproval {
		t.Fatalf("takeover pause view = %#v", view)
	}
	if !model.Stop() {
		t.Fatal("stop rejected while paused")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.State == core.StateIdle && !view.Visible })
	if view := model.View(); view.HasApproval || !view.HasUsage || !view.Usage.Cancelled {
		t.Fatalf("cancelled pause view = %#v", view)
	}
}

func TestFakeCancellationWithoutApprovalResolution(t *testing.T) {
	controller := fake.New()
	controller.Speed = 0
	model := hudmodel.New(controller.Status(), controller, newClock().Now)
	events, stop := controller.Subscribe()
	defer stop()

	model.OpenEntry()
	if !model.SubmitEntry("cancel at approval") {
		t.Fatal("typed submission rejected")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.HasApproval })
	approvalID := model.View().Approval.ID
	if !model.Stop() {
		t.Fatal("stop did not cancel")
	}
	driveFake(t, model, events, func(view hudmodel.View) bool { return view.State == core.StateIdle && !view.Visible })
	view := model.View()
	if view.HasApproval || !view.HasUsage || !view.Usage.Cancelled {
		t.Fatalf("cancelled view = %#v", view)
	}
	model.Apply(core.Event{Kind: core.EvApprovalResolved, Conversation: view.Conversation, Turn: view.Turn, Approval: &core.Approval{ID: approvalID, Outcome: core.ApprovalAllowed}})
	model.Apply(core.Event{Kind: core.EvApprovalRequested, Conversation: view.Conversation, Turn: view.Turn, Approval: &core.Approval{ID: approvalID}})
	if model.View().HasApproval || model.View().Visible {
		t.Fatal("stale approval reopened cancelled HUD")
	}
}
