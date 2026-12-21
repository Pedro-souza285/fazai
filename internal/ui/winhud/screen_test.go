package winhud

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestHUDScreenIsThePrimaryAtTheOrigin(t *testing.T) {
	left := screen{d: display{Dev: pxRect{-2560, -200, 0, 1240}}}
	primary := screen{d: display{Dev: pxRect{0, 0, 1920, 1080}}}
	got, err := hudScreen([]screen{left, primary})
	if err != nil || got.d.Dev != primary.d.Dev {
		t.Fatalf("picked %v (%v), want the primary", got.d.Dev, err)
	}
	away := screen{d: display{Dev: pxRect{100, 100, 900, 700}}}
	if got, _ := hudScreen([]screen{away, left}); got.d.Dev != away.d.Dev {
		t.Fatalf("without a primary picked %v, want the first", got.d.Dev)
	}
	if _, err := hudScreen(nil); !errors.Is(err, errNoScreen) {
		t.Fatalf("no monitors: %v", err)
	}
}

func TestDevRectTakesOnlyWholeLONGPixels(t *testing.T) {
	got, err := devRect(desktop.Rect{X: -1920, Y: -10, W: 1920, H: 1090})
	if err != nil || got != (pxRect{-1920, -10, 0, 1080}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, r := range []desktop.Rect{
		{X: 0.5, W: 10, H: 10},
		{W: math.NaN(), H: 10},
		{W: math.Inf(1), H: 10},
		{X: math.MaxInt32, W: 10, H: 10},
		{W: 0, H: 10},
		{W: 10, H: -10},
	} {
		if _, err := devRect(r); err == nil {
			t.Fatalf("accepted %v", r)
		}
	}
}

func TestSettingsDefaultsAndTurnEnds(t *testing.T) {
	s := settingsOf(core.Settings{})
	if s.edge != core.DefaultSettings().HUDEdge || s.overlay || s.yolo {
		t.Fatalf("zero settings: %+v", s)
	}
	if !settingsOf(core.Settings{Approvals: core.ApproveYolo}).yolo {
		t.Fatal("yolo not seen")
	}
	for ev, want := range map[core.Event]bool{
		{Kind: core.EvTurnDone}:                        true,
		{Kind: core.EvError}:                           true,
		{Kind: core.EvConversationReset}:               true,
		{Kind: core.EvState, State: core.StateDone}:    true,
		{Kind: core.EvState, State: core.StateIdle}:    true,
		{Kind: core.EvState, State: core.StateError}:   true,
		{Kind: core.EvState, State: core.StateWaiting}: false,
		{Kind: core.EvStepFinished}:                    false,
		{Kind: core.EvSettings}:                        false,
	} {
		if turnEnds(ev) != want {
			t.Fatalf("turnEnds(%v %v) = %t", ev.Kind, ev.State, !want)
		}
	}
}

func TestUnavailableOverlayNeverRunsAGuardedFunction(t *testing.T) {
	cause := errors.New("no overlay")
	o := unavailableOverlay{err: cause}
	ran := false
	fn := func() error { ran = true; return nil }
	if err := o.HideForCapture(context.Background(), fn); !errors.Is(err, cause) {
		t.Fatalf("HideForCapture: %v", err)
	}
	if err := o.PassThrough(context.Background(), fn); !errors.Is(err, cause) {
		t.Fatalf("PassThrough: %v", err)
	}
	if ran {
		t.Fatal("a guarded function ran without protection")
	}
	if o.Annotate(core.Annotation{}) != "" {
		t.Fatal("annotated without an overlay")
	}
}
