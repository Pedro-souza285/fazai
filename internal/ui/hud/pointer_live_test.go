package hud

import (
	"context"
	"fmt"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// TestLiveHUDPointerRestore proves the HUD integration with the virtual pointer: the same
// panel point hits before suppression, is blocked while the pass is inside fn even though a
// morph moves the capsule, and hits again only after the confirmed restore. The probe is
// well inside the panel and well outside the old island rect mapped through Placement.On, so
// restoring the stale island rect cannot pass.
func TestLiveHUDPointerRestore(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireLiveOutputs(t)
	l := startLiveHUD(t)
	h := l.h
	out := env.Layout[env.Focus]
	display := gdk.DisplayGetDefault()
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
	seat := display.DefaultSeat()
	if seat == nil {
		t.Fatal("the display has no seat")
	}
	seatCaps := func() gdk.SeatCapabilities { return gdk.BaseSeat(seat).Capabilities() }
	waitHUD(l, "the seat to have keyboard and pointer", func() bool {
		caps := seatCaps()
		return caps.Has(gdk.SeatCapabilityKeyboard) && caps.Has(gdk.SeatCapabilityPointer)
	}, func() string { return fmt.Sprintf("seat capabilities=%v", seatCaps()) })

	presses := 0
	controller, handle := gtkPressCounter(h, &presses)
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
	requireHUDPick(t, h, first.X+first.W/2, first.Y+first.H/2, "island baseline",
		hudPointerDiag(h, presses, seatCaps(), first, hudRegionPoint(t, h, first.X+first.W/2, first.Y+first.H/2), first.X+first.W/2, first.Y+first.H/2))
	islandScreen := hudScreenRect(t, h, first)
	islandPoint := hudRegionPoint(t, h, first.X+first.W/2, first.Y+first.H/2)
	clickHUD(l, in, "HUD island baseline", islandPoint)
	waitHUDPresses(l, &presses, 1, "HUD island baseline press", func() string {
		return hudPointerDiag(h, presses, seatCaps(), first, islandPoint, first.X+first.W/2, first.Y+first.H/2)
	})

	panel := layout.Scene{Shape: layout.Panel, StateClass: "fazai-error", Label: "Error", Close: true,
		Error: "The request failed and the error panel is open."}
	l.show(panel, nil)
	panelRegion := h.region
	if panelRegion == first || panelRegion.W <= first.W {
		t.Fatalf("HUD panel region %+v, want wider than island %+v", panelRegion, first)
	}
	if h.placed.Rect != panelRegion {
		t.Fatalf("HUD panel placement rect %+v, want newest region %+v", h.placed.Rect, panelRegion)
	}
	panelScreen := hudScreenRect(t, h, panelRegion)
	// Put the probe well inside the panel's right extension, clearly outside the old
	// island on the desktop, then map it back to surface coordinates through placement.
	probeScreenX := (int(islandScreen.X+islandScreen.W) + int(panelScreen.X+panelScreen.W)) / 2
	probeScreenY := int(panelScreen.Y + panelScreen.H/2)
	const probeInset = 16
	if probeScreenX < int(panelScreen.X)+probeInset || probeScreenX >= int(panelScreen.X+panelScreen.W)-probeInset ||
		probeScreenY < int(panelScreen.Y)+probeInset || probeScreenY >= int(panelScreen.Y+panelScreen.H)-probeInset {
		t.Fatalf("panel probe (%d,%d) is not well inside panel screen rect %+v", probeScreenX, probeScreenY, panelScreen)
	}
	if probeScreenX < int(islandScreen.X+islandScreen.W)+probeInset {
		t.Fatalf("panel probe x %d is not clearly outside old island screen right %d (island %+v, panel %+v)",
			probeScreenX, int(islandScreen.X+islandScreen.W), islandScreen, panelScreen)
	}
	originX, originY := hudWindowOrigin(t, h)
	probeX, probeY := probeScreenX-originX, probeScreenY-originY
	probe := hudRegionPoint(t, h, probeX, probeY)
	if probe.X != float64(probeScreenX) || probe.Y != float64(probeScreenY) {
		t.Fatalf("probe surface (%d,%d) maps to %+v, want (%d,%d) (window origin %d,%d)",
			probeX, probeY, probe, probeScreenX, probeScreenY, originX, originY)
	}
	probeDiag := func(region layout.Rect) string {
		return hudPointerDiag(h, presses, seatCaps(), region, probe, probeX, probeY)
	}
	pick := requireHUDPick(t, h, probeX, probeY, "panel probe before suppression", probeDiag(panelRegion))
	t.Logf("panel probe surface=(%d,%d) on-screen=%+v panel=%+v island=%+v pick=%s; %s",
		probeX, probeY, probe, panelScreen, islandScreen, hudWidgetTag(pick), probeDiag(panelRegion))

	// Control: the exact same panel point must hit before any suppression.
	clickHUD(l, in, "HUD panel control before suppression", probe)
	waitHUDPresses(l, &presses, 2, "HUD panel pre-suppression control press", func() string {
		return probeDiag(panelRegion)
	})

	// Return to the island so the old bounds are the island again before suppressing.
	l.show(island, nil)
	islandAgain := h.region
	islandAgainScreen := hudScreenRect(t, h, islandAgain)
	if probeScreenX < int(islandAgainScreen.X+islandAgainScreen.W)+probeInset {
		t.Fatalf("after island remorph probe x %d is not clearly outside island screen right %d (island %+v)",
			probeScreenX, int(islandAgainScreen.X+islandAgainScreen.W), islandAgainScreen)
	}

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

	l.show(panel, nil)
	moved := h.region
	if moved == first || moved.W <= first.W {
		t.Fatalf("HUD motion during suppression: region %+v, want wider than island %+v", moved, first)
	}
	if h.placed.Rect != moved {
		t.Fatalf("HUD placement during suppression = %+v, want newest region %+v", h.placed.Rect, moved)
	}
	movedScreen := hudScreenRect(t, h, moved)
	if probe.X < movedScreen.X+probeInset || probe.X >= movedScreen.X+movedScreen.W-probeInset ||
		probe.Y < movedScreen.Y+probeInset || probe.Y >= movedScreen.Y+movedScreen.H-probeInset {
		t.Fatalf("probe %+v is not well inside moved panel screen rect %+v; %s", probe, movedScreen, probeDiag(moved))
	}
	requireHUDPick(t, h, probeX, probeY, "panel probe while suppressed", probeDiag(moved))
	clickHUD(l, in, "HUD suppressed panel probe", probe)
	waitIdle(l, 250*time.Millisecond)
	if presses != 2 {
		t.Fatalf("HUD received %d presses while suppressed, want still 2; %s", presses, probeDiag(moved))
	}
	close(release)
	var passErr error
	waitHUD(l, "HUD PassThrough to restore", func() bool {
		select {
		case passErr = <-pass:
			return true
		default:
			return false
		}
	}, func() string { return probeDiag(h.region) })
	if passErr != nil {
		t.Fatalf("HUD pointer restoration: %v; %s", passErr, probeDiag(h.region))
	}
	requireHUDPick(t, h, probeX, probeY, "panel probe after restore", probeDiag(h.region))

	clickHUD(l, in, "HUD restored panel probe", probe)
	waitHUDPresses(l, &presses, 3, "HUD restored newest-region press", func() string {
		return probeDiag(h.region)
	})
}

func gtkPressCounter(h *HUD, presses *int) (*gtk.GestureClick, coreglib.SignalHandle) {
	press := gtk.NewGestureClick()
	press.SetPropagationPhase(gtk.PhaseCapture)
	handle := press.ConnectPressed(func(int, float64, float64) {
		*presses++
	})
	h.w.win.AddController(press)
	return press, handle
}

func waitHUD(l *liveHUD, what string, done func() bool, diag func() string) {
	l.t.Helper()
	wake := coreglib.TimeoutAdd(20, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(settleBudget)
	for !done() {
		if time.Now().After(deadline) {
			d := ""
			if diag != nil {
				d = "; " + diag()
			}
			l.t.Fatalf("%s: not within %v%s", what, settleBudget, d)
		}
		ctx.Iteration(true)
	}
}

func waitHUDPresses(l *liveHUD, presses *int, want int, what string, diag func() string) {
	l.t.Helper()
	waitHUD(l, what, func() bool { return *presses >= want }, diag)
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

// hudWindowOrigin maps the HUD window's top-left onto its monitor through Placement.On.
func hudWindowOrigin(t *testing.T, h *HUD) (int, int) {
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
	return g.X() + on.X - p.Rect.X, g.Y() + on.Y - p.Rect.Y
}

// hudScreenRect maps a surface-local rectangle to desktop logical coordinates through the
// placement, using monitor origin and Placement.On rather than guessing offsets.
func hudScreenRect(t *testing.T, h *HUD, r layout.Rect) desktop.Rect {
	t.Helper()
	if r.Empty() {
		t.Fatalf("the HUD region %+v is empty", r)
	}
	ox, oy := hudWindowOrigin(t, h)
	return desktop.Rect{X: float64(ox + r.X), Y: float64(oy + r.Y), W: float64(r.W), H: float64(r.H)}
}

// hudRegionPoint maps a surface-local point (x,y) through the capsule's placement onto its
// monitor.
func hudRegionPoint(t *testing.T, h *HUD, x, y int) desktop.Point {
	t.Helper()
	ox, oy := hudWindowOrigin(t, h)
	return desktop.Point{X: float64(ox + x), Y: float64(oy + y)}
}

// requireHUDPick verifies the effective GTK hit target at the surface-local point is a
// mapped widget inside the capsule, independent of Wayland input regions.
func requireHUDPick(t *testing.T, h *HUD, x, y int, what, diag string) gtk.Widgetter {
	t.Helper()
	hit := h.w.win.Pick(float64(x), float64(y), gtk.PickDefault)
	if hit == nil {
		t.Fatalf("%s: GTK pick at surface (%d,%d) returned nil; %s", what, x, y, diag)
	}
	base := gtk.BaseWidget(hit)
	if !base.Mapped() {
		t.Fatalf("%s: GTK pick at surface (%d,%d) = %s is not mapped; %s", what, x, y, hudWidgetTag(hit), diag)
	}
	sameCapsule := coreglib.BaseObject(hit).Native() == coreglib.BaseObject(h.w.capsule).Native()
	if !sameCapsule && !base.IsAncestor(h.w.capsule) {
		t.Fatalf("%s: GTK pick at surface (%d,%d) = %s, not inside capsule %s; %s",
			what, x, y, hudWidgetTag(hit), hudWidgetTag(h.w.capsule), diag)
	}
	return hit
}

func hudWidgetTag(w gtk.Widgetter) string {
	if w == nil {
		return "nil"
	}
	return fmt.Sprintf("%T native=%d", w, coreglib.BaseObject(w).Native())
}

func hudPointerDiag(h *HUD, presses int, caps gdk.SeatCapabilities, region layout.Rect, probe desktop.Point, sx, sy int) string {
	p := h.placed
	monitor := "none"
	if p.Monitor != nil {
		if g := p.Monitor.Geometry(); g != nil {
			monitor = fmt.Sprintf("%s %dx%d@%v at (%d,%d)", p.Monitor.Connector(),
				g.Width(), g.Height(), p.Monitor.Scale(), g.X(), g.Y())
		} else {
			monitor = p.Monitor.Connector() + " no-geometry"
		}
	}
	return fmt.Sprintf("presses=%d probe surface=(%d,%d) on-screen=(%.1f,%.1f) region=%+v placedRect=%+v win=%dx%d placement={edge=%d winW=%d winH=%d rect=%+v monitor=%s} seatCaps=%v",
		presses, sx, sy, probe.X, probe.Y, region, p.Rect, p.WinW, p.WinH, p.Edge, p.WinW, p.WinH, p.Rect, monitor, caps)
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
