package ui

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

// settingsTestCtl counts host reads of the current settings and can refuse writes without
// storing them. The embedded fake still owns the memory image; its own event bus is not the
// one the app subscribes to, so tests publish EvSettings explicitly after store.
type settingsTestCtl struct {
	*testController

	reads atomic.Int64

	mu        sync.Mutex
	updateErr error
}

func (c *settingsTestCtl) Settings() core.Settings {
	c.reads.Add(1)
	return c.testController.Settings()
}

func (c *settingsTestCtl) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	err := c.updateErr
	c.mu.Unlock()
	if err != nil {
		return err
	}
	return c.testController.Controller.UpdateSettings(s)
}

func (c *settingsTestCtl) failUpdates(err error) {
	c.mu.Lock()
	c.updateErr = err
	c.mu.Unlock()
}

func (c *settingsTestCtl) settingsReads() int64 { return c.reads.Load() }

func (c *settingsTestCtl) store(t *testing.T, s core.Settings) {
	t.Helper()
	if err := c.testController.Controller.UpdateSettings(s); err != nil {
		t.Fatalf("store settings: %v", err)
	}
}

func startSettingsRig(t *testing.T, st core.Status) (*windowRig, *settingsTestCtl, func() error) {
	t.Helper()
	r := newWindowRig(t, st)
	ctl := &settingsTestCtl{testController: r.ctl}
	ctl.store(t, r.ctl.Status().Settings)
	stop := startTestApp(t, r.app, ctl, false)
	r.loop.waitActivated(t)
	r.loop.flush(t)
	return r, ctl, stop
}

func publishStoredSettings(t *testing.T, ctl *settingsTestCtl, s core.Settings) {
	t.Helper()
	ctl.store(t, s)
	ctl.Publish(core.Event{Kind: core.EvSettings})
}

func publishActiveTurn(r *windowRig) {
	step := &core.Step{ID: "step-1", Tool: "screenshot", Title: "Looking", Status: core.StepRunning}
	r.ctl.Publish(core.Event{Kind: core.EvState, Conversation: "c1", Turn: 1, State: core.StateThinking})
	r.ctl.Publish(core.Event{Kind: core.EvUserMessage, Conversation: "c1", Turn: 1, Text: "open the docs"})
	r.ctl.Publish(core.Event{Kind: core.EvStepStarted, Conversation: "c1", Turn: 1, Step: step})
}

func anySettingsChange(c settingsChange) bool {
	return c.edgeChanged || c.overlayChanged || c.yoloChanged
}

func recordedKinds(w *recWindow) []core.EventKind {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]core.EventKind, 0, len(w.events))
	for _, ev := range w.events {
		out = append(out, ev.Kind)
	}
	return out
}

func TestSettingsSyncReportsOnlyEffectiveChanges(t *testing.T) {
	seed := core.DefaultSettings()
	seed.HUDEdge = ""
	tracker := seedSettingsSync(seed)

	// An explicit default edge is the same effective edge as the unset seed.
	if got := tracker.apply(core.DefaultSettings()); anySettingsChange(got) {
		t.Fatalf("effective seed apply = %+v, want no changes", got)
	}

	changed := core.DefaultSettings()
	changed.HUDEdge = "bottom"
	changed.ShowOverlay = false
	changed.Approvals = core.ApproveYolo
	first := tracker.apply(changed)
	if !first.edgeChanged || first.edge != "bottom" || !first.overlayChanged || first.overlay || !first.yoloChanged || !first.yolo {
		t.Fatalf("first change = %+v, want bottom edge, overlay off and Yolo on", first)
	}
	if got := tracker.apply(changed); anySettingsChange(got) {
		t.Fatalf("duplicate apply = %+v, want no changes", got)
	}

	unrelated := changed
	unrelated.Model = "claude-sonnet-4-7"
	unrelated.Effort = "high"
	unrelated.Language = "en-US"
	if got := tracker.apply(unrelated); anySettingsChange(got) {
		t.Fatalf("unrelated apply = %+v, want no host-visible changes", got)
	}
}

func TestAppSeedsYoloFromStatus(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   core.State
		visible bool
	}{
		{name: "idle", state: core.StateIdle, visible: false},
		{name: "active", state: core.StateThinking, visible: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := idleStatus()
			st.State = tc.state
			st.Settings.Approvals = core.ApproveYolo
			r, _, stop := startSettingsRig(t, st)

			v, _, _, _, _ := r.loop.currentHUD().snapshot()
			if !v.Yolo {
				t.Fatal("seeded HUD view has Yolo off, want on")
			}
			if v.Visible != tc.visible {
				t.Fatalf("seeded HUD visibility = %v, want %v", v.Visible, tc.visible)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestAppEvSettingsUpdatesYoloIdleAndActive(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state core.State
		turn  bool
	}{
		{name: "idle", state: core.StateIdle},
		{name: "active", state: core.StateThinking, turn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := idleStatus()
			st.State = tc.state
			r, ctl, stop := startSettingsRig(t, st)
			h := r.loop.currentHUD()

			if tc.turn {
				publishActiveTurn(r)
				r.sync(t, "active-before-settings")
			}
			before, _, _, _, _ := h.snapshot()

			on := core.DefaultSettings()
			on.Approvals = core.ApproveYolo
			reads := ctl.settingsReads()
			publishStoredSettings(t, ctl, on)
			r.sync(t, "yolo-on")

			after, _, _, _, _ := h.snapshot()
			if !after.Yolo {
				t.Fatal("HUD view after external Yolo on has Yolo off")
			}
			if after.Visible != before.Visible || after.State != before.State || after.UserMessage != before.UserMessage || after.StepCount != before.StepCount {
				t.Fatalf("settings changed the turn: before %+v, after %+v", before, after)
			}
			if got := ctl.settingsReads(); got != reads+1 {
				t.Fatalf("Settings reads for one EvSettings = %d, want %d", got, reads+1)
			}

			off := core.DefaultSettings()
			publishStoredSettings(t, ctl, off)
			r.sync(t, "yolo-off")
			after, _, _, _, _ = h.snapshot()
			if after.Yolo {
				t.Fatal("HUD view after external Yolo off has Yolo on")
			}
			if after.Visible != before.Visible || after.State != before.State || after.UserMessage != before.UserMessage || after.StepCount != before.StepCount {
				t.Fatalf("Yolo off changed the turn: before %+v, after %+v", before, after)
			}
			if err := stop(); err != nil {
				t.Fatalf("Run error: %v", err)
			}
		})
	}
}

func TestAppEvSettingsAppliesEdgeAndOverlayOnce(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	h := r.loop.currentHUD()

	changed := core.DefaultSettings()
	changed.HUDEdge = "bottom"
	changed.ShowOverlay = false
	ctl.store(t, changed)
	ctl.Publish(core.Event{Kind: core.EvSettings})
	ctl.Publish(core.Event{Kind: core.EvSettings})
	r.sync(t, "edge-overlay-off")

	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom"}) {
		t.Fatalf("SetEdge calls after duplicate settings events = %v, want [bottom]", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("Annotate after external overlay off = %q, want empty", got)
	}

	restore := core.DefaultSettings()
	publishStoredSettings(t, ctl, restore)
	r.sync(t, "edge-overlay-on")
	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom", "top"}) {
		t.Fatalf("SetEdge calls after restore = %v, want [bottom top]", got)
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got == "" {
		t.Fatal("Annotate after external overlay on returned empty")
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppSuccessfulSaveAndLocalEchoApplyOnce(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	r.showWindow(t)
	w := r.wins.only(t)
	h := r.loop.currentHUD()

	saved := core.DefaultSettings()
	saved.HUDEdge = "bottom"
	saved.ShowOverlay = false
	saved.Approvals = core.ApproveYolo
	ctl.store(t, saved)
	ctl.Publish(core.Event{Kind: core.EvSettings})
	r.onMain(t, func() { w.hooks.applied(saved) })
	ctl.Publish(core.Event{Kind: core.EvSettings})
	r.sync(t, "save-echo")

	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom"}) {
		t.Fatalf("SetEdge calls after a save and its echoes = %v, want [bottom]", got)
	}
	v, _, _, _, _ := h.snapshot()
	if !v.Yolo {
		t.Fatal("HUD view after a Yolo save has Yolo off")
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("Annotate after saved overlay off = %q, want empty", got)
	}

	unrelated := saved
	unrelated.Model = "claude-sonnet-4-7"
	unrelated.Effort = "high"
	unrelated.Language = "en-US"
	ctl.store(t, unrelated)
	ctl.Publish(core.Event{Kind: core.EvSettings})
	r.onMain(t, func() { w.hooks.applied(unrelated) })
	r.sync(t, "unrelated-save")

	if got := h.setEdgeCalls(); !slices.Equal(got, []string{"bottom"}) {
		t.Fatalf("SetEdge calls after unrelated settings = %v, want still [bottom]", got)
	}
	v, _, _, _, _ = h.snapshot()
	if !v.Yolo {
		t.Fatal("unrelated settings turned the HUD Yolo marker off")
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got != "" {
		t.Fatalf("unrelated settings changed the overlay: Annotate = %q, want empty", got)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppWindowStillGetsModelsAndSettingsEvents(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	r.showWindow(t)
	w := r.wins.only(t)

	list := core.ModelList{Agent: core.AgentClaude, Models: []core.ModelInfo{{ID: "opus", Name: "Opus", Default: true}}}
	reads := ctl.settingsReads()
	ctl.Publish(core.Event{Kind: core.EvModels, Models: &list})
	ctl.Publish(core.Event{Kind: core.EvSettings})
	r.sync(t, "settings-routed")

	kinds := recordedKinds(w)
	modelsAt := slices.Index(kinds, core.EvModels)
	settingsAt := slices.Index(kinds, core.EvSettings)
	healthAt := slices.Index(kinds, core.EvHealth)
	if modelsAt < 0 || settingsAt != modelsAt+1 || healthAt <= settingsAt {
		t.Fatalf("window event kinds = %v, want models, settings, then health", kinds)
	}
	if got := ctl.settingsReads(); got != reads+1 {
		t.Fatalf("Settings reads for one routed EvSettings = %d, want %d", got, reads+1)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppFailedSettingsUpdateLeavesHostUnchanged(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	h := r.loop.currentHUD()

	draft := core.DefaultSettings()
	draft.HUDEdge = "bottom"
	draft.ShowOverlay = false
	draft.Approvals = core.ApproveYolo
	ctl.failUpdates(errors.New("settings are locked"))
	if err := ctl.UpdateSettings(draft); err == nil {
		t.Fatal("refused UpdateSettings returned nil")
	}

	// Even a stray change signal carries no payload: the host rereads the unchanged memory image.
	reads := ctl.settingsReads()
	ctl.Publish(core.Event{Kind: core.EvSettings})
	r.sync(t, "failed-update")

	if got := h.setEdgeCalls(); len(got) != 0 {
		t.Fatalf("SetEdge calls after a failed update = %v, want none", got)
	}
	v, _, _, _, _ := h.snapshot()
	if v.Yolo {
		t.Fatal("a failed update turned the HUD Yolo marker on")
	}
	if got := r.ov.Annotate(rectAnn(10, 10, 20, 20, 0)); got == "" {
		t.Fatal("a failed update turned the overlay off")
	}
	if got := ctl.settingsReads(); got != reads+1 {
		t.Fatalf("Settings reads for stray EvSettings = %d, want %d", got, reads+1)
	}
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}
}

func TestAppSettingsEventsStopAtShutdown(t *testing.T) {
	r, ctl, stop := startSettingsRig(t, idleStatus())
	if err := stop(); err != nil {
		t.Fatalf("Run error: %v", err)
	}

	reads := ctl.settingsReads()
	changed := core.DefaultSettings()
	changed.Approvals = core.ApproveYolo
	ctl.store(t, changed)
	ctl.Publish(core.Event{Kind: core.EvSettings})
	if got := ctl.settingsReads(); got != reads {
		t.Fatalf("Settings reads after shutdown = %d, want %d", got, reads)
	}
	if got := ctl.unsubscribed.Load(); got != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", got)
	}
}
