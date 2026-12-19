package canvas

// This file is the overlay renderer's frame path. A Painter belongs to one output: Update turns
// the scene's immutable draw list into a cached raster layer when, and only when, the list, the
// output's logical size or the device scale changes; Paint composites that layer and strokes the
// pulse rings the caller sampled for this frame. Everything runs on the GTK main thread.

import (
	"errors"
	"math"

	"github.com/diamondburned/gotk4/pkg/cairo"
	"github.com/diamondburned/gotk4/pkg/pango"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Stroke and fill metrics in logical px. Every shape and ring is a double stroke: a dark halo
// under a coloured core, so it reads over both dark and light desktops. The core is a component
// against the halo it touches and needs 3:1 whatever lies below: at haloAlpha 0.9 the halo over
// white is #212121, 3.67:1 against the accent (0.6 left #6b6b6b, 1.2:1). The halo stays inside
// scene.StrokePad, which the scene used to decide which outputs a shape reaches.
const (
	coreWidth  = 3.0
	haloWidth  = coreWidth + 2*style.Space2
	haloAlpha  = 0.9
	dimAlpha   = 0.45 // the backdrop a highlight lays outside its cut-outs
	plateAlpha = 0.92 // label backing plate
	dotRadius  = style.StatusDot / 2
	dotHalo    = style.Space2
	rectRadius = style.RadiusMD
)

// Layer bounds. Cairo refuses images over 32767 px a side; the pixel cap bounds one layer to
// 256 MiB (4 bytes a pixel), comfortably above a full 8K output, so a bogus size fails with an
// error before any allocation is attempted. The logical size is held to the same side limit,
// whatever the scale, so label widths in Pango units (×1024) stay well inside a C int.
const (
	maxLayerSide   = 32767
	maxLayerPixels = 64 << 20
)

var (
	// ErrGeometry reports an output size or device scale that is not finite and positive.
	ErrGeometry = errors.New("canvas: invalid output size or scale")
	// ErrLayerSize reports a static layer that would exceed Cairo's or fazai's size bounds.
	ErrLayerSize = errors.New("canvas: static layer too large")
)

// rgb is a colour in Cairo's 0..1 channels.
type rgb struct{ r, g, b float64 }

func unitRGB(c style.RGB) rgb {
	return rgb{float64(c.R) / 255, float64(c.G) / 255, float64(c.B) / 255}
}

// stateDot is the component-contrast variant of a state's accent. Every state these roles use
// has one; the paint tests pin that.
func stateDot(s core.State) rgb {
	c, _ := style.Accent(s)
	return unitRGB(c.Dot)
}

// The overlay palette. The roles reuse the HUD's accents: accent is the thinking blue (also the
// focus ring), warn the approval amber, ok the done green. Halos, dim and plates are the HUD plate.
var (
	roleColors = [...]rgb{
		scene.ColorAccent: stateDot(core.StateThinking),
		scene.ColorWarn:   stateDot(core.StateWaiting),
		scene.ColorOk:     stateDot(core.StateDone),
	}
	plateColor = unitRGB(style.HUDPlate)
	labelColor = unitRGB(style.HUDLabel)
	ringColor  = roleColors[scene.ColorAccent]
)

// roleColor maps a scene role to its colour; an unknown role is the accent, as in the scene.
func roleColor(c scene.Color) rgb {
	if int(c) < len(roleColors) {
		return roleColors[c]
	}
	return roleColors[scene.ColorAccent]
}

// Painter renders one output's overlay. It is not safe for concurrent use: every method runs on
// the GTK main thread.
type Painter struct {
	// seed is an empty image surface. Layers are made with CreateSimilar on it, which reports
	// failure as a surface status, where gotk4's CreateImageSurface panics.
	seed *cairo.Surface
	// fonts and font are made on the first label and reused for every later one.
	fonts *pango.Context
	font  *pango.FontDescription

	// The inputs the current layer was built from; ok is false until a build succeeds.
	list          *scene.DrawList
	width, height float64
	scale         float64
	ok            bool
	closed        bool

	// layer is the static raster, nil when nothing static is drawn. Its top-left sits at
	// device pixel (lx, ly) of the output; inv is 1/scale.
	layer  *cairo.Surface
	lx, ly float64
	inv    float64
}

// NewPainter returns a Painter with nothing to draw.
func NewPainter() *Painter {
	// The size is a constant 0×0, valid for Cairo and needing no pixel buffer, so no input
	// reaches gotk4's panic on a bad status; only Cairo failing a struct-sized malloc could.
	return &Painter{seed: cairo.CreateImageSurface(cairo.FormatARGB32, 0, 0)}
}

// Update prepares the static content for list on an output of width × height logical px drawn at
// scale device px per logical px. A nil list draws nothing static. When list (compared by
// pointer: draw lists are immutable), size and scale all equal the last successful call, it does
// nothing. On error the painter keeps no static content, so Paint draws rings only, and the next
// call rebuilds.
func (p *Painter) Update(list *scene.DrawList, width, height, scale float64) error {
	if p.closed {
		return ErrClosed
	}
	if p.ok && list == p.list && width == p.width && height == p.height && scale == p.scale {
		return nil
	}
	p.drop()
	// The layer is composited at 1/scale, so the scale must have a finite, positive reciprocal:
	// zero, negative, NaN and infinite scales fail this, as do scales so small (below about
	// 5.6e-309) that the reciprocal overflows. Somewhat larger subnormal scales have a finite
	// reciprocal and pass; drawing at them, Cairo refuses the underflowing matrix and Update
	// returns that error.
	inv := 1 / scale
	if !positive(width) || !positive(height) || !positive(inv) {
		return ErrGeometry
	}
	if width > maxLayerSide || height > maxLayerSide ||
		width*scale > maxLayerSide || height*scale > maxLayerSide {
		return ErrLayerSize
	}
	layer, lx, ly, err := p.build(list, width, height, scale)
	if err != nil {
		return err
	}
	p.layer, p.lx, p.ly, p.inv = layer, lx, ly, inv
	p.list, p.width, p.height, p.scale, p.ok = list, width, height, scale, true
	return nil
}

// Static reports whether the painter has static content to draw.
func (p *Painter) Static() bool { return p.layer != nil }

// Paint draws the prepared static layer, then rings on top, into cr, whose user space is the
// output's logical space. It only reads prepared state: no allocation, measurement or layout.
// rings are surface-local samples for this frame, as scene.Model.Rings returns them.
func (p *Painter) Paint(cr *cairo.Context, rings []scene.Ring) {
	if p.layer != nil {
		cr.Save()
		cr.SetOperator(cairo.OperatorOver)
		cr.Scale(p.inv, p.inv)
		cr.SetSourceSurface(p.layer, p.lx, p.ly)
		cr.Paint()
		cr.Restore()
	}
	if len(rings) == 0 {
		return
	}
	cr.Save()
	cr.SetOperator(cairo.OperatorOver)
	cr.SetLineCap(cairo.LineCapRound)
	for _, r := range rings {
		paintRing(cr, r)
	}
	cr.Restore()
}

// paintRing strokes one pulse sample. Every pulse kind is the same ring.
func paintRing(cr *cairo.Context, r scene.Ring) {
	if !(r.Radius > 0) || !(r.Alpha > 0) {
		return
	}
	a := math.Min(r.Alpha, 1)
	cr.NewPath()
	cr.Arc(r.X, r.Y, r.Radius, 0, 2*math.Pi)
	cr.SetLineWidth(haloWidth)
	cr.SetSourceRGBA(plateColor.r, plateColor.g, plateColor.b, haloAlpha*a)
	cr.StrokePreserve()
	cr.SetLineWidth(coreWidth)
	cr.SetSourceRGBA(ringColor.r, ringColor.g, ringColor.b, a)
	cr.Stroke()
}

// Close releases the layer and the seed surface. It is idempotent; Update then fails with
// ErrClosed and Paint draws only rings.
func (p *Painter) Close() {
	p.drop()
	if p.seed != nil {
		p.seed.Close()
		p.seed = nil
	}
	p.fonts, p.font = nil, nil
	p.closed = true
}

// drop releases the static layer and forgets its inputs.
func (p *Painter) drop() {
	if p.layer != nil {
		p.layer.Close()
		p.layer = nil
	}
	p.list, p.ok = nil, false
}

func positive(v float64) bool { return v > 0 && !math.IsInf(v, 1) }
