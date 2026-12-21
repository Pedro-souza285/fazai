package winhud

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// loopCut is rectangle at of src.
func loopCut(t testing.TB, src *canvas, at pxRect) *canvas {
	t.Helper()
	var c canvas
	if err := c.resize(at.w(), at.h()); err != nil {
		t.Fatal(err)
	}
	if err := c.copyRect(src, at); err != nil {
		t.Fatal(err)
	}
	return &c
}

func TestIdleStartRegistersAndShowsNothing(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	r.noFailures(t)
	if len(r.ov.refs) != 1 || r.ov.refs[0].role != rolePassive {
		t.Fatalf("registered %d surfaces, want the passive capsule only", len(r.ov.refs))
	}
	if p := r.passive(); p.visible || p.presents != 0 || p.role != rolePassive {
		t.Fatalf("idle capsule: visible %t, presents %d, role %v", p.visible, p.presents, p.role)
	}
	if len(r.ov.show) != 1 || !r.ov.show[0] {
		t.Fatalf("overlay setting %v, want the default (on) once", r.ov.show)
	}
	if len(r.ov.displays) != 1 || r.ov.displays[0].Dev != (pxRect{0, 0, 1920, 1080}) {
		t.Fatalf("overlay displays %v", r.ov.displays)
	}
	if r.plat.timerOn {
		t.Fatalf("idle HUD armed a timer for %v", r.plat.timer)
	}
}

func TestApprovalShowsCapsuleWithButtonWindowsOverIt(t *testing.T) {
	st := loopWaiting("q1", time.Date(2026, 12, 21, 12, 1, 0, 0, time.UTC))
	r := newLoopRig(t, st)
	r.noFailures(t)
	p := r.passive()
	if !p.visible || p.presents != 1 {
		t.Fatalf("capsule visible %t after %d presents", p.visible, p.presents)
	}
	w, h := r.l.painter.size()
	if p.w != w || p.h != h || p.x != (1920-w)/2 || p.y != style.HUDMarginTop {
		t.Fatalf("capsule %d×%d at (%d, %d), want %d×%d centred at the top margin", p.w, p.h, p.x, p.y, w, h)
	}
	for _, a := range []Action{ActionAllow, ActionDeny} {
		tg := r.button(t, a)
		s := tg.ops.(*loopSurface)
		if s.role != roleInteractive || !s.visible {
			t.Fatalf("%v window: role %v visible %t", a, s.role, s.visible)
		}
		if s.x != p.x+tg.at.x0 || s.y != p.y+tg.at.y0 || s.w != tg.at.w() || s.h != tg.at.h() {
			t.Fatalf("%v window at (%d, %d) %d×%d, want its button %v over the capsule", a, s.x, s.y, s.w, s.h, tg.at)
		}
		if tg.t.ApprovalID != "q1" {
			t.Fatalf("%v bound to %q", a, tg.t.ApprovalID)
		}
		// The window shows exactly the capsule's pixels at rest under it.
		if !bytes.Equal(s.pix, loopCut(t, &r.l.painter.base, tg.at).pix) {
			t.Fatalf("%v window pixels differ from the capsule under it", a)
		}
	}
	for _, ref := range r.ov.refs {
		if ref.ops.visible != ref.intended {
			t.Fatalf("a window's visibility bypassed the overlay")
		}
	}
}

func TestLevelEventsNeverRepresent(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateListening})
	before := r.passive().presents
	for i := range 20 {
		r.event(core.Event{Kind: core.EvLevel, Level: float64(i) / 20})
	}
	if got := r.passive().presents; got != before {
		t.Fatalf("voice levels presented %d more frames", got-before)
	}
	if len(r.plat.texts[0].drawn) == 0 {
		t.Fatal("listening capsule drew no text")
	}
}

func TestLiveYoloAndOverlaySettings(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	settings := func(mut func(*core.Settings)) {
		s := core.DefaultSettings()
		mut(&s)
		r.ctl.settings = s
		r.event(core.Event{Kind: core.EvSettings})
	}
	settings(func(s *core.Settings) { s.Approvals = core.ApproveYolo })
	if !r.l.model.View().Yolo || !r.passive().visible {
		t.Fatalf("Yolo on: marker %t, capsule visible %t", r.l.model.View().Yolo, r.passive().visible)
	}
	presents := r.passive().presents
	// The echo of the same save changes nothing on screen.
	settings(func(s *core.Settings) { s.Approvals = core.ApproveYolo })
	if r.passive().presents != presents || len(r.ov.show) != 1 {
		t.Fatalf("an identical settings event presented %d frames and set the overlay %v", r.passive().presents-presents, r.ov.show)
	}
	settings(func(s *core.Settings) { s.Approvals = core.ApproveYolo; s.ShowOverlay = false })
	if len(r.ov.show) != 2 || r.ov.show[1] {
		t.Fatalf("overlay settings %v, want on then off", r.ov.show)
	}
	settings(func(s *core.Settings) { s.ShowOverlay = false })
	if r.l.model.View().Yolo || r.passive().visible {
		t.Fatal("Yolo off at idle still shows the capsule")
	}
	r.noFailures(t)
}

func TestBottomEdgePlacesAboveTheWorkAreaEdge(t *testing.T) {
	st := loopWaiting("q1", time.Time{})
	st.Settings.HUDEdge = "bottom"
	r := newLoopRig(t, st)
	p := r.passive()
	if want := 1040 - p.h - style.HUDMarginBottom; p.y != want {
		t.Fatalf("bottom capsule at y %d, want %d", p.y, want)
	}
	top := core.DefaultSettings()
	r.ctl.settings = top
	r.event(core.Event{Kind: core.EvSettings})
	if p.y != style.HUDMarginTop {
		t.Fatalf("after moving to the top the capsule is at y %d", p.y)
	}
	for _, a := range []Action{ActionAllow, ActionDeny} {
		tg := r.button(t, a)
		if s := tg.ops.(*loopSurface); s.y != p.y+tg.at.y0 {
			t.Fatalf("%v window stayed at y %d", a, s.y)
		}
	}
}

func TestTerminalEventsEndTheOverlayTurn(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	r.event(core.Event{Kind: core.EvStepStarted, Step: &core.Step{ID: "s", Title: "Looking"}})
	if r.ov.endTurns != 0 {
		t.Fatal("a step ended the turn")
	}
	r.event(core.Event{Kind: core.EvTurnDone, Usage: &core.Usage{}}, core.Event{Kind: core.EvState, State: core.StateDone})
	if r.ov.endTurns != 2 {
		t.Fatalf("endTurn called %d times, want once per terminal event", r.ov.endTurns)
	}
}

func TestDeadlineTimerHidesTheResultWithoutSpinning(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	r.event(core.Event{Kind: core.EvAssistantMessage, Text: "Done."}, core.Event{Kind: core.EvState, State: core.StateDone})
	v := r.l.model.View()
	if !v.HasDeadline || !r.plat.timerOn {
		t.Fatalf("result has deadline %t, timer armed %t", v.HasDeadline, r.plat.timerOn)
	}
	if want := v.NextDeadline.Sub(r.clock.now()); r.plat.timer != want {
		t.Fatalf("timer armed for %v, want %v", r.plat.timer, want)
	}
	sets := r.plat.timerSets
	r.l.settle() // nothing changed: the timer stays as armed
	if r.plat.timerSets != sets {
		t.Fatal("an idle settle rearmed the timer")
	}
	r.clock.t = v.NextDeadline
	r.plat.timerOn = false
	r.l.timer()
	r.l.settle()
	if r.passive().visible {
		t.Fatal("the result outlived its deadline")
	}
	if r.plat.timerOn {
		t.Fatalf("nothing is due but the timer is armed for %v", r.plat.timer)
	}
	r.noFailures(t)
}

func TestDueOverlayDeadlineIsNotRearmedAfterFiring(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	r.ov.next = r.clock.now().Add(-time.Second) // an overlay that keeps reporting a due deadline
	r.l.settle()
	if !r.plat.timerOn || r.plat.timer != minTimer {
		t.Fatalf("a due deadline armed %v (on %t), want the minimum", r.plat.timer, r.plat.timerOn)
	}
	r.plat.timerOn = false
	r.l.timer()
	sets := r.plat.timerSets
	for range 3 {
		r.l.settle()
	}
	if r.plat.timerSets != sets {
		t.Fatalf("a fired, due deadline was rearmed %d times", r.plat.timerSets-sets)
	}
	r.ov.next = r.clock.now().Add(time.Second)
	r.l.settle()
	if r.plat.timerSets != sets+1 || r.plat.timer != time.Second {
		t.Fatalf("a new deadline armed %v after %d sets", r.plat.timer, r.plat.timerSets-sets)
	}
}

func TestEarlyTimerRearmsForTheRest(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	due := r.clock.now().Add(100 * time.Millisecond)
	r.ov.next = due
	r.l.settle()
	r.clock.advance(60 * time.Millisecond) // the timer arrives early
	r.l.timer()
	r.l.settle()
	if !r.plat.timerOn || r.plat.timer != 40*time.Millisecond {
		t.Fatalf("early timer rearmed %v (on %t), want the remaining 40ms", r.plat.timer, r.plat.timerOn)
	}
}

func TestDisplayChangeRemakesFontsOnlyForANewDPI(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", time.Time{}))
	w1, _ := r.l.painter.size()
	r.plat.ss[0].work = pxRect{0, 0, 1920, 1000}
	r.l.displaysChanged()
	r.l.settle()
	if len(r.plat.texts) != 1 {
		t.Fatalf("a work area change made %d fonts", len(r.plat.texts))
	}
	r.plat.ss = []screen{loopScreen(t, 192)}
	r.l.displaysChanged()
	r.l.settle()
	if len(r.plat.texts) != 2 || r.plat.closed != 1 {
		t.Fatalf("a DPI change made %d fonts and freed %d", len(r.plat.texts), r.plat.closed)
	}
	if w2, _ := r.l.painter.size(); w2 != 2*w1 || r.passive().w != w2 {
		t.Fatalf("at 2× the capsule is %d px wide (presented %d), was %d", w2, r.passive().w, w1)
	}
	// The buttons show the new painter's pixels.
	tg := r.button(t, ActionAllow)
	if got := tg.ops.(*loopSurface); got.w != tg.at.w() || !bytes.Equal(got.pix, loopCut(t, &r.l.rest, tg.at).pix) {
		t.Fatal("a button window kept pixels of the old DPI")
	}
	r.noFailures(t)
}

func TestMonitorListFailureStopsTheHUD(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	r.plat.ssErr = errors.New("no monitors")
	r.l.displaysChanged()
	r.l.settle()
	if len(r.fails) != 1 {
		t.Fatalf("failures %v, want one", r.fails)
	}
}

func TestPresentFailureStopsTheHUD(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	r.passive().presentErr = errors.New("gone")
	r.event(core.Event{Kind: core.EvState, State: core.StateThinking})
	if len(r.fails) != 1 {
		t.Fatalf("failures %v, want one", r.fails)
	}
}

func TestUnpreparableFrameHidesAndStopsTheHUD(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", time.Time{}))
	if !r.passive().visible {
		t.Fatal("question not shown")
	}
	r.plat.texts[0].measureErr = errors.New("font gone")
	r.event(core.Event{Kind: core.EvStepStarted, Step: &core.Step{ID: "s2", Title: "Next"}})
	if r.passive().visible {
		t.Fatal("an unpreparable frame left the old question on screen")
	}
	for _, tg := range r.l.targets {
		if tg.ops.(*loopSurface).visible || tg.inUse {
			t.Fatal("a button stayed live without a frame")
		}
	}
	// A HUD that can't draw can't show the Yolo marker either: it stops rather than run blind.
	if len(r.fails) != 1 {
		t.Fatalf("failures %v, want one", r.fails)
	}
}

func TestStaleFiredDeadlineDoesNotHideTheOtherSourcesLaterOne(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	r.event(core.Event{Kind: core.EvAssistantMessage, Text: "Done."}, core.Event{Kind: core.EvState, State: core.StateDone})
	result := r.l.model.View().NextDeadline
	due := r.clock.now().Add(50 * time.Millisecond)
	r.ov.next = due // earlier than the result, and the overlay keeps reporting it after it fires
	r.l.settle()
	if r.plat.timer != 50*time.Millisecond {
		t.Fatalf("timer %v, want the overlay's 50ms", r.plat.timer)
	}
	r.clock.t = due
	r.l.timer()
	r.l.settle()
	if want := result.Sub(due); !r.plat.timerOn || r.plat.timer != want {
		t.Fatalf("timer %v (on %t), want the result's remaining %v", r.plat.timer, r.plat.timerOn, want)
	}
}

func TestCreationAndRegistrationFailuresCleanUp(t *testing.T) {
	plat := &loopPlatformFake{ss: []screen{loopScreen(t, 96)}, surfaceErr: errors.New("no windows")}
	ov := &loopOverlayFake{allowed: true, log: &plat.log}
	l := newHUDLoop(plat, ov, &loopCtl{}, nil, func(error) {})
	if err := l.start(core.Status{Settings: core.DefaultSettings()}); err == nil {
		t.Fatal("start without windows succeeded")
	}
	plat.surfaceErr = nil
	ov.registerErr = errors.New("refused")
	l = newHUDLoop(plat, ov, &loopCtl{}, nil, func(error) {})
	if err := l.start(core.Status{Settings: core.DefaultSettings()}); err == nil {
		t.Fatal("start with a refused registration succeeded")
	}
	if len(plat.surfaces) != 1 || !plat.surfaces[0].destroyed {
		t.Fatal("an unregistered window was not destroyed")
	}
}

func TestCloseUnregistersThenDestroysEverything(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", time.Time{}))
	r.l.settle()
	if err := r.l.close(); err != nil {
		t.Fatal(err)
	}
	for _, ref := range r.ov.refs {
		if !ref.unregistered || !ref.ops.destroyed {
			t.Fatalf("a %v window survived close", ref.role)
		}
	}
	if r.plat.closed != 1 {
		t.Fatalf("fonts freed %d times", r.plat.closed)
	}
	// Late work after close is inert.
	r.l.apply(core.Event{Kind: core.EvState, State: core.StateThinking})
	r.l.timer()
	r.l.settle()
	if err := r.l.close(); err != nil {
		t.Fatal(err)
	}
}

func TestUnchangedViewsDoNotAllocate(t *testing.T) {
	for name, st := range map[string]core.Status{
		"hidden":   {State: core.StateIdle},
		"question": loopWaiting("q1", loopExpiry),
	} {
		r := newLoopRig(t, st)
		presents := r.passive().presents
		allocs := testing.AllocsPerRun(50, func() {
			r.l.dirty = true
			r.l.settle()
		})
		if allocs != 0 || r.passive().presents != presents {
			t.Fatalf("%s: an unchanged view allocated %v times per settle and presented %d frames", name, allocs, r.passive().presents-presents)
		}
	}
}

func TestRecoverableOverlayFailuresKeepTheHUDAndItsDeadline(t *testing.T) {
	warn := func(msg string) error { return overlayWarning{errors.New(msg)} }
	for name, err := range map[string]error{
		"warning":          warn("drawing too large"),
		"wrapped warning":  fmt.Errorf("winhud: overlay: %w", warn("restoration retried")),
		"joined warnings":  errors.Join(warn("drawing too large"), fmt.Errorf("retry: %w", warn("restoration retried"))),
		"multi-%w warning": fmt.Errorf("%w; %w", warn("a"), warn("b")),
	} {
		r := newLoopRig(t, core.Status{State: core.StateIdle})
		r.ov.tickErr = err
		r.ov.next = r.clock.now().Add(250 * time.Millisecond)
		for range 3 {
			r.l.settle()
		}
		r.noFailures(t)
		if !r.plat.timerOn || r.plat.timer != 250*time.Millisecond || r.plat.timerSets != 1 {
			t.Fatalf("%s: timer %v on %t after %d sets, want the returned deadline armed once", name, r.plat.timer, r.plat.timerOn, r.plat.timerSets)
		}
		// Due and fired, the same retry deadline is not rearmed in a loop.
		r.clock.t = r.ov.next
		r.l.timer()
		sets := r.plat.timerSets
		for range 3 {
			r.l.settle()
		}
		if r.plat.timerSets != sets {
			t.Fatalf("%s: a due retry deadline spun the timer", name)
		}
	}
}

func TestOtherOverlayFailuresStopTheHUD(t *testing.T) {
	cause := errors.New("draw failed")
	warn := overlayWarning{errors.New("drawing too large")}
	for name, err := range map[string]error{
		"plain":                cause,
		"wrapped":              fmt.Errorf("winhud: overlay: %w", cause),
		"hard beside warning":  errors.Join(warn, cause),
		"warning beside hard":  errors.Join(cause, fmt.Errorf("x: %w", warn)),
		"multi-%w with a hard": fmt.Errorf("%w: %w", warn, cause),
	} {
		r := newLoopRig(t, core.Status{State: core.StateIdle})
		r.ov.tickErr = err
		r.l.settle()
		if len(r.fails) != 1 {
			t.Fatalf("%s: failures %v, want one", name, r.fails)
		}
	}
}
