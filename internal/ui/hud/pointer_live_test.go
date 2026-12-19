package hud

import (
	"context"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// TestLiveHUDPointerRestore proves the HUD integration with the virtual pointer: while the
// pass is inside fn a morph still moves the capsule's visual/latest bounds but no press reaches
// it, and the confirmed restore accepts a press in those newest bounds. The probe is the panel's
// new right edge, outside the island's old rect, so restoring the stale island rect cannot pass.
func TestLiveHUDPointerRestore(t *testing.T) {
	env := uitest.RequireLiveOutputs(t)
	l := startLiveHUD(t)
	h := l.h
	out := env.Layout[env.Focus]
	in := wayland.NewInput()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := in.ReleaseAll(ctx); err != nil {
			t.Errorf("release virtual input: %v", err)
		}
	})
	l.offThread("warm the virtual keyboard", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), commandBudget)
		defer cancel()
		return in.Keys(ctx, []string{"shift"})
	})
	l.offThread("warm the virtual pointer", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), commandBudget)
		defer cancel()
		return in.Move(ctx, desktop.Point{X: out.Logical.X + out.Logical.W - 8, Y: out.Logical.Y + out.Logical.H - 8})
	})

	presses := 0
	controller, handle := gtkLegacyPressCounter(h, &presses)
	defer func() {
		coreglib.BaseObject(controller).HandlerDisconnect(handle)
		h.w.win.RemoveController(controller)
	}()

	island := layout.Scene{Shape: layout.Island, StateClass: "fazai-thinking", Label: "Thinking"}
	l.show(island, nil)
	requireHUDPlacement(t, h, env)
	first := h.region
	if first.Empty() {
		t.Fatal("the shown island has an empty input region")
	}
	if h.placed.Rect != first {
		t.Fatalf("HUD placement rect %+v, want the island input region %+v", h.placed.Rect, first)
	}
	point := hudRegionPoint(t, h, first.X+first.W/2, first.Y+first.H/2)
	clickHUD(l, in, "HUD island baseline", point)
	l.iterate("HUD island baseline press", func() bool { return presses >= 1 })

	inside := make(chan struct{})
	release := make(chan struct{})
	pass := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 2*settleBudget)
	defer cancel()
	go func() {
		pass <- l.coord.PassThrough(ctx, func() error {
			close(inside)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	l.iterate("HUD PassThrough to enter fn", func() bool {
		select {
		case <-inside:
			return true
		default:
			return false
		}
	})

	panel := layout.Scene{Shape: layout.Panel, StateClass: "fazai-error", Label: "Error", Close: true,
		Error: "The request failed and the error panel is open."}
	l.show(panel, nil)
	moved := h.region
	if moved == first || moved.W <= first.W {
		t.Fatalf("HUD motion during suppression: region %+v, want wider than island %+v", moved, first)
	}
	if h.placed.Rect != moved {
		t.Fatalf("HUD placement during suppression = %+v, want newest region %+v", h.placed.Rect, moved)
	}
	edgeX := moved.X + moved.W - 3
	if edgeX <= first.X+first.W {
		t.Fatalf("HUD probe x %d is not outside the island rect ending at %d", edgeX, first.X+first.W)
	}
	edge := hudRegionPoint(t, h, edgeX, moved.Y+moved.H/2)
	clickHUD(l, in, "HUD suppressed newest edge", edge)
	waitIdle(l, 250*time.Millisecond)
	if presses != 1 {
		t.Fatalf("HUD received %d presses while suppressed, want still 1", presses)
	}
	close(release)
	var passErr error
	l.iterate("HUD PassThrough to restore", func() bool {
		select {
		case passErr = <-pass:
			return true
		default:
			return false
		}
	})
	if passErr != nil {
		t.Fatalf("HUD pointer restoration: %v", passErr)
	}

	clickHUD(l, in, "HUD restored newest edge", edge)
	l.iterate("HUD restored newest-edge press", func() bool { return presses >= 2 })
}

func gtkLegacyPressCounter(h *HUD, presses *int) (*gtk.EventControllerLegacy, coreglib.SignalHandle) {
	legacy := gtk.NewEventControllerLegacy()
	legacy.SetPropagationPhase(gtk.PhaseCapture)
	handle := legacy.ConnectEvent(func(ev gdk.Eventer) bool {
		if gdk.BaseEvent(ev).EventType() == gdk.ButtonPress {
			*presses++
		}
		return false
	})
	h.w.win.AddController(legacy)
	return legacy, handle
}

// requireHUDPlacement checks the capsule sits on the layout's focused output at its
// geometry and scale before anything is clicked.
func requireHUDPlacement(t *testing.T, h *HUD, env uitest.OutputEnv) {
	t.Helper()
	p := h.placed
	if p.Monitor == nil {
		t.Fatal("the HUD capsule has no placed monitor")
	}
	if got := p.Monitor.Connector(); got != env.Focus {
		t.Fatalf("the HUD capsule is on %s, want focused output %s", got, env.Focus)
	}
	g := p.Monitor.Geometry()
	if g == nil {
		t.Fatal("the HUD's monitor has no geometry")
	}
	want := env.Layout[env.Focus]
	got := desktop.Rect{X: float64(g.X()), Y: float64(g.Y()), W: float64(g.Width()), H: float64(g.Height())}
	if got != want.Logical {
		t.Fatalf("the HUD monitor is %+v, want %+v", got, want.Logical)
	}
	if p.Monitor.Scale() != want.Scale {
		t.Fatalf("the HUD monitor scale is %v, want %v", p.Monitor.Scale(), want.Scale)
	}
}

// hudRegionPoint maps a surface-local point (x,y) through the capsule's placement on its
// monitor; the anchor and centring offset come from Placement.On, never guessed here.
func hudRegionPoint(t *testing.T, h *HUD, x, y int) desktop.Point {
	t.Helper()
	p := h.placed
	if p.Monitor == nil {
		t.Fatal("the HUD capsule has no placed monitor")
	}
	g := p.Monitor.Geometry()
	if g == nil {
		t.Fatal("the HUD's monitor has no geometry")
	}
	on := p.On(g.Width(), g.Height())
	if on.Empty() {
		t.Fatalf("the HUD capsule %+v has no place on a %dx%d monitor", p.Rect, g.Width(), g.Height())
	}
	return desktop.Point{
		X: float64(g.X() + on.X - p.Rect.X + x),
		Y: float64(g.Y() + on.Y - p.Rect.Y + y),
	}
}

func clickHUD(l *liveHUD, in *wayland.Input, what string, p desktop.Point) {
	l.t.Helper()
	if err := uitest.PrivateWayland(); err != nil {
		l.t.Fatalf("%s: refusing to send input: %v", what, err)
	}
	l.offThread(what, func() error {
		ctx, cancel := context.WithTimeout(l.t.Context(), commandBudget)
		defer cancel()
		return in.Click(ctx, p, desktop.ButtonLeft, 1)
	})
}

func waitIdle(l *liveHUD, d time.Duration) {
	end := time.Now().Add(d)
	l.iterate("idle main-loop time", func() bool { return !time.Now().Before(end) })
}
