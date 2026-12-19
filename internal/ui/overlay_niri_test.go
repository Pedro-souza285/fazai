package ui

// Live click-through overlay proof on a private niri winit session (Boat only,
// driven by internal/ui/testdata/live-niri.sh). One output, real App.NewApp,
// real wayland.Screen captures at full size — the same things the multi-output
// sway suite proves, independently, on niri.
//
// Scene flow: bare base -> paused HUD (static frame) -> Annotate (visible) ->
// HideForCapture (all fazai surfaces hidden mid-fn) -> restored -> cleared back
// to the paused HUD frame.

import (
	"context"
	"fmt"
	"image"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/wayland"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// minAnnPixels is the diff count that counts as a meaningful annotation change.
const minAnnPixels = 256

func TestLiveNiriOverlay(t *testing.T) {
	uitest.Live(t)
	env := uitest.RequireNiriOutputs(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()

	// Runtime check before trusting the harness layout: the real Wayland
	// registry must report exactly the outputs live-niri.sh discovered via
	// niri IPC, and screencopy must work on the named output.
	screen := &wayland.Screen{}
	outs, err := screen.Outputs(ctx)
	if err != nil {
		t.Fatalf("wayland outputs: %v", err)
	}
	if len(outs) != 1 {
		t.Fatalf("private niri session has %d outputs, want 1", len(outs))
	}
	if err := env.CheckOutputs(outs, env.Names()); err != nil {
		t.Fatalf("wayland outputs disagree with harness layout: %v", err)
	}

	shotE := func() (desktop.Capture, error) {
		c, err := screen.Capture(ctx, env.Focus)
		if err != nil {
			return c, err
		}
		return c, uitest.CheckFullSize(c)
	}
	shot := func() desktop.Capture {
		c, err := shotE()
		if err != nil {
			t.Fatalf("capture %s: %v", env.Focus, err)
		}
		return c
	}
	// diff counts exactly-different pixels within the region.
	diff := func(a, b desktop.Capture, within image.Rectangle) int {
		n, err := uitest.DiffPixels(a.Image, b.Image, within, 0)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	save := func(scene string, c desktop.Capture) error {
		return uitest.WriteCapture(env.Dir, scene, c)
	}
	saveT := func(scene string, c desktop.Capture) {
		if err := save(scene, c); err != nil {
			t.Fatalf("write %s: %v", scene, err)
		}
	}
	full := func(c desktop.Capture) image.Rectangle { return c.Image.Bounds() }

	// stable returns a frame satisfying ok (nil = any) that is pixel-identical
	// to the previous frame: the settled state, not a mid-animation one.
	stable := func(what string, ok func(desktop.Capture) bool) desktop.Capture {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		var prev desktop.Capture
		for {
			c := shot()
			if ok == nil || ok(c) {
				if prev.Image != nil && diff(prev, c, full(c)) == 0 {
					return c
				}
				prev = c
			} else {
				prev = desktop.Capture{}
			}
			if time.Now().After(deadline) {
				if err := save("niri-stuck-"+what, c); err != nil {
					t.Logf("saving stuck frame: %v", err)
				}
				t.Fatalf("%s did not reach a stable frame", what)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	ctl := newTestController(core.Status{
		State:        core.StateIdle,
		Conversation: core.Conversation{ID: "niri-1"},
		Settings:     core.DefaultSettings(),
	})
	app := NewApp()
	ov := app.Overlay()
	stop := startTestApp(t, app, ctl, true)

	// Activation barrier: returns only after GTK is up and a hide/restore round
	// has presented, so every surface is in its intended state.
	actCtx, actCancel := context.WithTimeout(ctx, 10*time.Second)
	defer actCancel()
	if err := ov.HideForCapture(actCtx, func() error { return nil }); err != nil {
		t.Fatalf("activation barrier failed: %v", err)
	}

	base := stable("base", nil)
	saveT("niri-base", base)

	// A paused HUD is a static frame (no caret, no timers) once the morph ends.
	ctl.Publish(core.Event{Kind: core.EvState, Conversation: "niri-1", Turn: 1,
		State: core.StatePaused, Text: "You moved the mouse"})
	paused := stable("paused", func(c desktop.Capture) bool {
		return diff(c, base, full(c)) > 0
	})
	saveT("niri-paused", paused)

	// The paused HUD's own footprint: a band at the output's top center where it
	// anchors, disjoint from the annotation below.
	lo := env.Layout[env.Focus].Logical
	hudArea := uitest.CaptureRect(paused, desktop.Rect{
		X: lo.X + lo.W/2 - 220, Y: lo.Y + 10, W: 440, H: 50,
	})
	if n := diff(paused, base, hudArea); n < minAnnPixels {
		t.Fatalf("paused HUD footprint is only %d changed pixels, want >= %d", n, minAnnPixels)
	}

	// Annotate at a point well clear of the HUD (top-center of the output).
	annRect := desktop.Rect{
		X: lo.X + lo.W*0.30 - 100,
		Y: lo.Y + lo.H*0.72 - 50,
		W: 200, H: 100,
	}
	id := ov.Annotate(core.Annotation{Kind: core.AnnRect, Rect: annRect, Color: "accent"})
	if id == "" {
		t.Fatal("Overlay.Annotate returned an empty id")
	}
	region := uitest.CaptureRect(base, annRect)
	if region.Empty() {
		t.Fatalf("annotation rect %v maps to no pixels on %s", annRect, env.Focus)
	}
	annotated := stable("annotated", func(c desktop.Capture) bool {
		return diff(c, paused, region) >= minAnnPixels
	})
	saveT("niri-annotate", annotated)
	// The paused HUD must still be there alongside the annotation.
	if n := diff(annotated, base, hudArea); n < minAnnPixels {
		t.Fatalf("HUD footprint shrank to %d changed pixels while annotated", n)
	}

	// Inside fn every fazai surface is hidden and presented: the frame must be
	// pixel-identical to the bare base (zero tolerance).
	capCtx, capCancel := context.WithTimeout(ctx, 10*time.Second)
	defer capCancel()
	if err := ov.HideForCapture(capCtx, func() error {
		hidden, err := shotE()
		if err != nil {
			return err
		}
		if err := save("niri-hidden", hidden); err != nil {
			return err
		}
		if n, err := uitest.DiffPixels(hidden.Image, base.Image, full(hidden), 0); err != nil {
			return err
		} else if n != 0 {
			return fmt.Errorf("%d fazai pixels leaked during HideForCapture", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}

	// Restore: the exact annotated frame must come back.
	restored := stable("restored", func(c desktop.Capture) bool {
		return diff(c, paused, region) >= minAnnPixels
	})
	saveT("niri-restored", restored)
	if n := diff(restored, annotated, full(restored)); n != 0 {
		t.Fatalf("restored frame differs from annotated frame by %d pixels", n)
	}

	// Clear: back to the paused-HUD frame exactly (HUD stays up).
	ov.ClearAnnotations(id)
	cleared := stable("cleared", func(c desktop.Capture) bool {
		return diff(c, annotated, region) > 0
	})
	saveT("niri-cleared", cleared)
	if n := diff(cleared, paused, full(cleared)); n != 0 {
		t.Fatalf("cleared frame differs from paused frame by %d pixels", n)
	}

	if err := stop(); err != nil {
		t.Fatalf("App.Run returned error on shutdown: %v", err)
	}
	if ctl.unsubscribed.Load() != 1 {
		t.Fatalf("controller unsubscribe count = %d, want 1", ctl.unsubscribed.Load())
	}
}
