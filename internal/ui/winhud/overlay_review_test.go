package winhud

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	uicanvas "github.com/nathabonfim59/fazai/internal/ui/canvas"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// Overlay review: full-size synthetic frames of every annotation role, pt-BR and de-DE labels
// (fixtures, not product copy) and a ring at full opacity, composited over a light and a dark
// desktop. Contrast is measured on full-resolution rendered pixels and logged; with
// FAZAI_HUD_REVIEW=1 each frame is also printed as a uitest PNG block. The portable test uses
// fake glyphs, overlay_windows_test.go the real GDI fonts.

var reviewDPIs = []int{120, 144, 192}

// reviewBackdrops are a light and a dark desktop under the overlay.
var reviewBackdrops = []struct {
	name string
	c    style.RGB
}{
	{"light", style.RGB{R: 0xff, G: 0xff, B: 0xff}},
	{"dark", style.RGB{R: 0x10, G: 0x10, B: 0x10}},
}

const (
	reviewW, reviewH = 1280, 800
	reviewRingX      = 1100
	reviewRingY      = 650
)

// reviewRects are one rectangle per role, edges on whole pixels.
var reviewRects = []struct {
	role string
	x    int
}{{"accent", 100}, {"ok", 400}, {"warn", 700}}

// reviewLabels are the localized labels with their anchors, set on pixel centres.
var reviewLabels = []struct {
	name  string
	at    desktop.Point
	color string
	text  string
}{
	{"pt-BR", desktop.Point{X: 200.5, Y: 350.5}, "accent", "Clique em “Salvar alterações” para confirmar a configuração de privacidade da conta"},
	{"de-DE", desktop.Point{X: 100.5, Y: 600.5}, "warn", "Klicke auf „Änderungen übernehmen“, um die Datenschutzeinstellungen zu bestätigen"},
}

// reviewFrame paints the review scene for a display at dpi into a full-size canvas.
func reviewFrame(t *testing.T, dpi int, text textRaster) (*canvas, []annLabel) {
	t.Helper()
	sc := mustScale(t, dpi)
	m := scene.New()
	m.SetOutputs([]desktop.Output{{Name: "R", Logical: desktop.Rect{W: reviewW, H: reviewH}, Scale: 1}})
	now := time.Unix(0, 0)
	for _, r := range reviewRects {
		if !m.Add(r.role, core.Annotation{Kind: core.AnnRect, Color: r.role, Rect: desktop.Rect{X: float64(r.x), Y: 100, W: 200, H: 100}}, now) {
			t.Fatalf("%s rect not added", r.role)
		}
	}
	for _, l := range reviewLabels {
		if !m.Add(l.name, core.Annotation{Kind: core.AnnLabel, From: l.at, Color: l.color, Text: l.text}, now) {
			t.Fatalf("%s label not added", l.name)
		}
	}
	list := m.List("R")
	_, labels, err := layoutMarks(list, reviewW, reviewH, sc, text)
	if err != nil {
		t.Fatal(err)
	}
	if len(labels) != len(reviewLabels) {
		t.Fatalf("%d labels laid out, want %d", len(labels), len(reviewLabels))
	}
	var c canvas
	if err := c.resize(reviewW, reviewH); err != nil {
		t.Fatal(err)
	}
	clear(c.pix)
	paintMarks(&c, 0, 0, list, labels, sc)
	ring := []scene.Ring{{Kind: core.PulseClick, X: reviewRingX + 0.5, Y: reviewRingY + 0.5, Radius: scene.PulseRadius, Alpha: 1}}
	paintRings(&c, 0, 0, ring, sc)
	return &c, labels
}

// composite lays c over an opaque backdrop.
func composite(c *canvas, bg style.RGB) *canvas {
	out := &canvas{pix: make([]byte, len(c.pix)), w: c.w, h: c.h}
	for i := 0; i < len(c.pix); i += 4 {
		inv := 0xff - uint32(c.pix[i+3])
		out.pix[i] = uint8(uint32(c.pix[i]) + div255(uint32(bg.B)*inv))
		out.pix[i+1] = uint8(uint32(c.pix[i+1]) + div255(uint32(bg.G)*inv))
		out.pix[i+2] = uint8(uint32(c.pix[i+2]) + div255(uint32(bg.R)*inv))
		out.pix[i+3] = 0xff
	}
	return out
}

// pair measures a component pixel against the adjacent pixel it is read against.
func pair(c *canvas, name string, fx, fy, bx, by int) measured {
	fg, bg := nrgbaAt(c, fx, fy), nrgbaAt(c, bx, by)
	return measured{name, roleComponent, fg, bg, uitest.ContrastRatio(fg, bg), uitest.MinComponentContrast}
}

// reviewMeasure measures every reviewed element of a composited frame.
func reviewMeasure(c *canvas, labels []annLabel, sc scale) []measured {
	coreW, haloW := sc.devf(uicanvas.StrokeCore), sc.devf(uicanvas.StrokeHalo)
	// A halo pixel whose centre is past the core and inside the halo on both sides.
	dh := (coreW + haloW) / 4
	var out []measured
	for _, r := range reviewRects {
		hx := int(math.Floor(float64(r.x) - dh))
		out = append(out, pair(c, r.role+" stroke on its halo", r.x-1, 150, hx, 150))
	}
	for i, l := range labels {
		name := reviewLabels[i].name
		in := pxRect{l.plate.x0 + l.padX, l.plate.y0 + l.padY, l.plate.x1 - l.padX, l.plate.y1 - l.padY}
		fg, bg, q := inkContrast(c, in)
		out = append(out, measured{name + " label text on plate", roleText, fg, bg, q, uitest.MinTextContrast})
		ax, ay := int(math.Floor(l.ax)), int(math.Floor(l.ay))
		r, h := sc.devf(uicanvas.DotRadius), sc.devf(uicanvas.DotHalo)
		out = append(out, pair(c, name+" anchor dot on its halo", ax, ay, ax+int(math.Round(r+h/2)), ay))
	}
	rk := scene.PulseRadius * float64(sc.dpi) / baseDPI
	out = append(out, pair(c, "ring at full opacity on its halo",
		reviewRingX+int(math.Round(rk)), reviewRingY, reviewRingX+int(math.Round(rk+dh)), reviewRingY))
	return out
}

// reviewOverlay renders, logs, checks and optionally emits the review frames at every DPI.
func reviewOverlay(t *testing.T, tag string, newText func(t *testing.T, dpi int) textRaster) {
	for _, dpi := range reviewDPIs {
		frame, labels := reviewFrame(t, dpi, newText(t, dpi))
		for _, b := range reviewBackdrops {
			c := composite(frame, b.c)
			name := fmt.Sprintf("overlay-%s-%s", tag, b.name)
			emitReview(t, name, dpi, c)
			for _, m := range reviewMeasure(c, labels, mustScale(t, dpi)) {
				t.Logf("%s dpi%d: %v", name, dpi, m)
				if m.ratio < m.min {
					t.Errorf("%s dpi%d: %v below the floor", name, dpi, m)
				}
			}
		}
	}
}

func TestOverlayReviewFrames(t *testing.T) {
	reviewOverlay(t, "cells", func(t *testing.T, dpi int) textRaster { return newCells(t, dpi) })
}
