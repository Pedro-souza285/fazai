package winhud

import (
	"errors"
	"fmt"
	"math"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	uicanvas "github.com/nathabonfim59/fazai/internal/ui/canvas"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// annFont is the label type role: FontLabel is TypeStrong, the Linux canvas's label type.
const annFont = FontLabel

// errDrawingTooLarge reports drawings whose layer would pass the canvas bounds, such as a
// highlight's dim over a display larger than a layer may be. Nothing is allocated for it.
var errDrawingTooLarge = errors.New("winhud: overlay drawing is too large to show")

// annRoles are the role colours: the HUD's component-contrast accents, thinking blue for the
// accent, approval amber for warn and done green for ok, as on Linux.
var annRoles = [...]style.RGB{
	scene.ColorAccent: stateDot(core.StateThinking),
	scene.ColorWarn:   stateDot(core.StateWaiting),
	scene.ColorOk:     stateDot(core.StateDone),
}

func stateDot(s core.State) style.RGB {
	c, _ := style.Accent(s)
	return c.Dot
}

// annRole maps a scene role to its colour; an unknown role is the accent, as in the scene.
func annRole(c scene.Color) style.RGB {
	if int(c) < len(annRoles) {
		return annRoles[c]
	}
	return annRoles[scene.ColorAccent]
}

// tint is c at opacity a (clamped to 0..1) as a premultiplied pixel.
func tint(c style.RGB, a float64) premul {
	if !(a > 0) {
		return premul{}
	}
	al := uint32(math.Min(a, 1)*0xff + 0.5)
	return premul{uint8(div255(uint32(c.B) * al)), uint8(div255(uint32(c.G) * al)), uint8(div255(uint32(c.R) * al)), uint8(al)}
}

// annLabel is one label laid out on a display, in display device pixels. Once rasterized its
// lines' masks hold the text and painting it only composites.
type annLabel struct {
	plate                    pxRect
	ax, ay                   float64 // anchor dot centre
	color                    style.RGB
	text                     []string // the wrapped lines
	lines                    []mask   // one per line, made by rasterizeLabels
	textW, lineH, padX, padY int
}

// fbox accumulates a union of rectangles in fractional device pixels. A NaN edge poisons it.
type fbox struct {
	x0, y0, x1, y1 float64
	set, bad       bool
}

func (b *fbox) add(x0, y0, x1, y1 float64) {
	if math.IsNaN(x0) || math.IsNaN(y0) || math.IsNaN(x1) || math.IsNaN(y1) {
		b.bad = true
		return
	}
	if !b.set {
		b.x0, b.y0, b.x1, b.y1, b.set = x0, y0, x1, y1, true
		return
	}
	b.x0, b.y0 = math.Min(b.x0, x0), math.Min(b.y0, y0)
	b.x1, b.y1 = math.Max(b.x1, x1), math.Max(b.y1, y1)
}

// pixels is the box's device pixel extent inside a w×h display, empty when nothing is inside
// or an extent was not a number. Every edge is clamped to the display before it is converted.
func (b fbox) pixels(w, h int) pxRect {
	if !b.set || b.bad {
		return pxRect{}
	}
	fw, fh := float64(w), float64(h)
	r := pxRect{
		int(math.Floor(clampTo(b.x0, fw))), int(math.Floor(clampTo(b.y0, fh))),
		int(math.Ceil(clampTo(b.x1, fw))), int(math.Ceil(clampTo(b.y1, fh))),
	}
	if r.empty() {
		return pxRect{}
	}
	return r
}

// clampTo is v within [0, hi]; infinities clamp to the ends.
func clampTo(v, hi float64) float64 { return math.Min(math.Max(v, 0), hi) }

// layoutMarks prepares list for a w×h display at sc: the device box of everything drawn, inside
// the display, and every label laid out with its text rasterized through t. Geometry is in
// display device pixels (win32.Screen outputs have scale 1); only sizes follow the DPI. t is
// needed only when the list has labels. A box past the canvas bounds is errDrawingTooLarge,
// found before any label is rasterized.
func layoutMarks(list *scene.DrawList, w, h int, sc scale, t textRaster) (pxRect, []annLabel, error) {
	if list == nil || (!list.Dim && len(list.Items) == 0) {
		return pxRect{}, nil, nil
	}
	pad := sc.devf(scene.StrokePad)
	var b fbox
	if list.Dim {
		b.add(0, 0, float64(w), float64(h))
	}
	var labels []annLabel
	for _, it := range list.Items {
		switch it.Kind {
		case core.AnnCircle, core.AnnRect:
			b.add(it.Rect.X-pad, it.Rect.Y-pad, it.Rect.X+it.Rect.W+pad, it.Rect.Y+it.Rect.H+pad)
		case core.AnnArrow:
			x0, y0, x1, y1 := span(it.From, it.To, it.HeadL, it.HeadR)
			b.add(x0-pad, y0-pad, x1+pad, y1+pad)
		case core.AnnLabel:
			if t == nil {
				return pxRect{}, nil, errNoText
			}
			l, err := measureLabel(it, w, h, sc, t)
			if err != nil {
				return pxRect{}, nil, err
			}
			labels = append(labels, l)
			b.add(float64(l.plate.x0), float64(l.plate.y0), float64(l.plate.x1), float64(l.plate.y1))
			r := sc.devf(uicanvas.DotRadius + uicanvas.DotHalo)
			b.add(it.From.X-r, it.From.Y-r, it.From.X+r, it.From.Y+r)
		}
	}
	box := b.pixels(w, h)
	if box.empty() {
		return pxRect{}, nil, nil
	}
	if _, err := canvasBytes(box.w(), box.h()); err != nil {
		return pxRect{}, nil, overlayWarning{fmt.Errorf("%w: %w", errDrawingTooLarge, err)}
	}
	if err := rasterizeLabels(labels, t); err != nil {
		return pxRect{}, nil, err
	}
	return box, labels, nil
}

// span is the bounding box of pts.
func span(pts ...desktop.Point) (x0, y0, x1, y1 float64) {
	x0, y0, x1, y1 = pts[0].X, pts[0].Y, pts[0].X, pts[0].Y
	for _, q := range pts[1:] {
		x0, y0 = math.Min(x0, q.X), math.Min(y0, q.Y)
		x1, y1 = math.Max(x1, q.X), math.Max(y1, q.Y)
	}
	return x0, y0, x1, y1
}

// measureLabel wraps the label's text at the HUD panel width (less on a narrow display), cuts
// it with "…" where it would run past the display's height and places its plate below-right of
// the anchor, flipped when that crosses an edge, then kept inside. It allocates no masks:
// rasterizeLabels makes them once the whole drawing is known to fit.
func measureLabel(it scene.Item, w, h int, sc scale, t textRaster) (annLabel, error) {
	m := min(sc.dev(uicanvas.LabelMargin), min(w, h)/4)
	padX, padY := sc.dev(uicanvas.LabelPadX), sc.dev(uicanvas.LabelPadY)
	lineH := max(1, sc.dev(annFont.Spec().Line))
	wrapW := max(1, min(uicanvas.LabelWrapW, sc.logicalLen(w-2*m-2*padX)))
	maxLines := max(1, (h-2*m-2*padY)/lineH)

	text, complete := flatten(it.Text, false)
	wrapped, ok := wrapLine(text, annFont, wrapW, maxLines, true, t)
	strs := make([]string, len(wrapped))
	for i, l := range wrapped {
		strs[i] = l.s
	}
	if (!ok || !complete) && len(strs) > 0 {
		last := len(strs) - 1
		strs[last] = fitEnd(strs[last]+ellipsis, annFont, wrapW, t)
	}
	adv := 0
	for _, s := range strs {
		adv = max(adv, t.Advance(s, annFont))
	}
	if err := t.takeErr(); err != nil {
		return annLabel{}, fmt.Errorf("winhud: measure label: %w", err)
	}
	textW := max(1, sc.dev(adv))
	pw, ph := textW+2*padX, len(strs)*lineH+2*padY

	gap := sc.dev(uicanvas.LabelGap)
	ax, ay := clampInt(math.Round(it.From.X)), clampInt(math.Round(it.From.Y))
	x := ax + gap
	if x+pw > w-m {
		x = ax - gap - pw
	}
	y := ay + gap
	if y+ph > h-m {
		y = ay - gap - ph
	}
	x, y = fitSpan(x, pw, m, w-m), fitSpan(y, ph, m, h-m)

	return annLabel{
		plate: pxRect{x, y, x + pw, y + ph},
		ax:    it.From.X,
		ay:    it.From.Y,
		color: annRole(it.Color),
		text:  strs,
		textW: textW,
		lineH: lineH,
		padX:  padX,
		padY:  padY,
	}, nil
}

// rasterizeLabels sizes every label line's coverage mask, refusing a total past the canvas
// bounds before anything is allocated (labels may overlap, so their masks can outgrow the
// drawing), then draws each line into its own part of one arena.
func rasterizeLabels(labels []annLabel, t textRaster) error {
	total := 0
	for _, l := range labels {
		if len(l.text) == 0 {
			continue
		}
		n, err := canvasBytes(l.textW, len(l.text)*l.lineH)
		if err != nil {
			return overlayWarning{fmt.Errorf("%w: %w", errDrawingTooLarge, err)}
		}
		if n /= 4; n > maxCanvasBytes-total { // one coverage byte a pixel
			return overlayWarning{fmt.Errorf("%w: label text needs more than %d bytes", errDrawingTooLarge, maxCanvasBytes)}
		}
		total += n
	}
	arena := make([]byte, total)
	for i := range labels {
		l := &labels[i]
		n := l.textW * l.lineH
		l.lines = make([]mask, len(l.text))
		for j, s := range l.text {
			l.lines[j] = mask{cov: arena[:n:n], w: l.textW, h: l.lineH}
			arena = arena[n:]
			if s == "" {
				continue
			}
			if err := t.draw(l.lines[j], s, annFont); err != nil {
				return fmt.Errorf("winhud: draw label: %w", err)
			}
		}
	}
	return nil
}

// fitSpan moves [v, v+size) inside [lo, hi], pinning it to lo when it cannot fit.
func fitSpan(v, size, lo, hi int) int {
	if size >= hi-lo {
		return lo
	}
	return min(max(v, lo), hi-size)
}

// paintMarks draws list into c, which must be clear and whose top-left is display device pixel
// (ox, oy): the dim backdrop with its highlight holes, then every item in scene order. It
// consumes prepared labels only: no measuring, OS calls, state changes or allocation.
func paintMarks(c *canvas, ox, oy int, list *scene.DrawList, labels []annLabel, sc scale) {
	if list == nil {
		return
	}
	dx, dy := float64(ox), float64(oy)
	halo := tint(style.HUDPlate, uicanvas.HaloAlpha)
	if list.Dim {
		c.dim(list.Holes, dx, dy, tint(style.HUDPlate, uicanvas.DimAlpha))
	}
	haloW, coreW := sc.devf(uicanvas.StrokeHalo), sc.devf(uicanvas.StrokeCore)
	next := 0
	for _, it := range list.Items {
		col := opaque(annRole(it.Color))
		switch it.Kind {
		case core.AnnCircle:
			e := ellipseOf(it.Rect, dx, dy)
			strokeShape(c, e, haloW, halo)
			strokeShape(c, e, coreW, col)
		case core.AnnRect:
			r := roundRect{it.Rect.X + it.Rect.W/2 - dx, it.Rect.Y + it.Rect.H/2 - dy, it.Rect.W / 2, it.Rect.H / 2, 0}
			r.rad = max(0, min(sc.devf(uicanvas.RectRadius), r.hw, r.hh))
			strokeShape(c, roundRectLine{r}, haloW, halo)
			strokeShape(c, roundRectLine{r}, coreW, col)
		case core.AnnArrow:
			a := arrowOf(it, dx, dy)
			strokeShape(c, a, haloW, halo)
			strokeShape(c, a, coreW, col)
		case core.AnnLabel:
			if next < len(labels) {
				c.paintLabel(labels[next], ox, oy, sc)
				next++
			}
		}
	}
}

// paintLabel draws a prepared label: plate, text in the HUD label colour, anchor dot.
func (c *canvas) paintLabel(l annLabel, ox, oy int, sc scale) {
	plate := shift(l.plate, ox, oy)
	c.fillRoundRect(plate, sc.devf(uicanvas.LabelRadius), tint(style.HUDPlate, uicanvas.PlateAlpha))
	for i, m := range l.lines {
		c.drawMask(m, plate.x0+l.padX, plate.y0+l.padY+i*l.lineH, opaque(style.HUDLabel))
	}
	cx, cy := l.ax-float64(ox), l.ay-float64(oy)
	r := sc.devf(uicanvas.DotRadius)
	c.fillDisc(cx, cy, r+sc.devf(uicanvas.DotHalo), tint(style.HUDPlate, uicanvas.HaloAlpha))
	c.fillDisc(cx, cy, r, opaque(l.color))
}
