package winhud

import (
	"math"
	"time"

	uicanvas "github.com/nathabonfim59/fazai/internal/ui/canvas"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Pulse bounds. The scene's envelope (radius 0 → 28 logical px over 450 ms) is the design's;
// these only cap what a burst of tool calls can make the overlay draw.
const (
	// maxPulses is the most rings running at once; more are dropped until one ends.
	maxPulses = 32
	// pulseFrame is the tick interval while a ring runs.
	pulseFrame = 16 * time.Millisecond
)

// ringRadius is r's radius in device pixels: the scene's radius is in logical pixels of the
// design, while its position is already device pixels.
func ringRadius(r scene.Ring, sc scale) float64 {
	return r.Radius * float64(sc.dpi) / baseDPI
}

// ringsBox is the device box, inside a w×h display, that rings can touch at their full size,
// so the box stays put while they grow and the layer reuses its buffer.
func ringsBox(rings []scene.Ring, w, h int, sc scale) pxRect {
	reach := scene.PulseRadius*float64(sc.dpi)/baseDPI + sc.devf(uicanvas.StrokeHalo)/2
	var b fbox
	for _, r := range rings {
		b.add(r.X-reach, r.Y-reach, r.X+reach, r.Y+reach)
	}
	return b.pixels(w, h)
}

// paintRings strokes each ring sample into c, whose top-left is display pixel (ox, oy): a dark
// halo under the accent core, both fading with the ring. Every pulse kind is the same ring.
func paintRings(c *canvas, ox, oy int, rings []scene.Ring, sc scale) {
	haloW, coreW := sc.devf(uicanvas.StrokeHalo), sc.devf(uicanvas.StrokeCore)
	ring := annRole(scene.ColorAccent)
	for _, r := range rings {
		rad := ringRadius(r, sc)
		if !(rad > 0) || !(r.Alpha > 0) {
			continue
		}
		a := math.Min(r.Alpha, 1)
		l := circleLine(r.X-float64(ox), r.Y-float64(oy), rad)
		strokeShape(c, l, haloW, tint(style.HUDPlate, uicanvas.HaloAlpha*a))
		strokeShape(c, l, coreW, tint(ring, a))
	}
}
