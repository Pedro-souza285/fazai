package winhud

import (
	"errors"
	"fmt"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// textRaster is one monitor DPI's fonts. It measures for the Composer (logical pixels) and
// rasterizes prepared lines into coverage masks (device pixels). The Win32 side backs it with
// GDI; tests use a deterministic fake.
type textRaster interface {
	Measurer
	// scale is the DPI the fonts were made for.
	scale() scale
	// takeErr returns the first measuring failure since the last call and forgets it. Advance
	// cannot report errors, so a frame is only accepted when this is nil after composing.
	takeErr() error
	// draw renders s in font f into m (cleared by the caller), left-aligned at x = 0 and
	// vertically centred, clipped to m.
	draw(m mask, s string, f Font) error
}

// painter turns frames into pixels for one DPI. prepare does all the costly work when the
// frame changes: it composes and measures, rasterizes each line and button label once into
// masks, and draws the capsule at rest into a cached base plus each button's hovered look as a
// small tile. paint then only copies into a destination the caller sized with fit: it never
// measures, calls the OS, allocates or changes the painter, so a hover costs one copy. A DPI
// or font change makes a new painter.
type painter struct {
	text  textRaster
	sc    scale
	comp  *Composer
	frame *Frame

	texts  []mask   // one per Frame.Texts entry, empty for an empty line
	labels []mask   // one per Frame.Buttons entry, shared by its rest and hover looks
	arena  []byte   // the masks' coverage, reused frame to frame
	boxes  []pxRect // the masks' device boxes while rasterizing, reused

	base  canvas      // the frame at rest, every button unhovered
	tiles []hoverTile // one per button: its device rectangle drawn hovered
}

// hoverTile is a button's rectangle as it looks under the pointer, over the plate.
type hoverTile struct {
	target Target
	at     pxRect
	pix    canvas
}

var (
	errNoText    = errors.New("winhud: no text raster")
	errNoFrame   = errors.New("winhud: no frame is prepared")
	errDstSize   = errors.New("winhud: destination is not the prepared frame's size")
	errFrameSize = errors.New("winhud: frame is larger than any surface")
	errMasks     = errors.New("winhud: masks are not the frame's")
	errTiles     = errors.New("winhud: hover tiles are not the frame's")
)

func newPainter(t textRaster) (*painter, error) {
	if t == nil {
		return nil, errNoText
	}
	c, err := NewComposer(t)
	if err != nil {
		return nil, err
	}
	return &painter{text: t, sc: t.scale(), comp: c}, nil
}

// prepare makes v on a monitor of logical bounds b the frame paint draws. changed is false
// when the frame is the one already prepared: nothing was measured, drawn or allocated, and
// the caller need not fit, paint or present. On an error nothing is left prepared: current is
// nil until a later prepare succeeds, so the caller hides the capsule rather than keep showing
// an older frame (a stale question, or one missing its Yolo marker).
func (p *painter) prepare(v hudmodel.View, b Bounds) (changed bool, err error) {
	f, _ := p.comp.Update(v, b)
	if err := p.text.takeErr(); err != nil {
		p.fail()
		return true, fmt.Errorf("winhud: measure text: %w", err)
	}
	if f == p.frame {
		return false, nil
	}
	if err := p.rasterize(f); err != nil {
		p.fail()
		return true, err
	}
	if err := p.allocate(f); err != nil {
		p.fail()
		return true, err
	}
	if err := p.render(f, &p.base, p.tiles); err != nil {
		p.fail()
		return true, err
	}
	p.frame = f
	return true, nil
}

// fail forgets everything prepared. The composer goes too: it caches its last frame, which
// was measured with a failing font, and the next prepare must compose afresh.
func (p *painter) fail() {
	p.comp, _ = NewComposer(p.text) // p.text is not nil: newPainter checked
	p.frame = nil
	p.base.drop()
	p.tiles = p.tiles[:0]
	p.texts, p.labels = p.texts[:0], p.labels[:0]
}

// current is the prepared frame, for hit testing; nil or empty when nothing is shown.
func (p *painter) current() *Frame { return p.frame }

// turnPage turns the prepared frame's decision one page for t, a target of its Previous or Next
// button. When it reports true the caller prepares again, which draws the other page. Next is
// refused until the page on screen was reported with markPresented.
func (p *painter) turnPage(t Target) bool {
	return p.frame != nil && p.comp.turnPage(t)
}

// markPresented records that f was really on screen; the caller must not report a frame whose
// window is hidden, by a capture guard or otherwise. Anything but the prepared frame is
// ignored. When it reports true every page has been seen, and preparing again adds Allow.
func (p *painter) markPresented(f *Frame) bool {
	return f != nil && f == p.frame && p.comp.presented(f)
}

// size is the prepared frame in device pixels; 0×0 when nothing is shown.
func (p *painter) size() (w, h int) { return p.base.w, p.base.h }

// fit sizes dst for the prepared frame, reusing its buffer when it has room. Call it after a
// prepare that reported a change; paint then never allocates. With nothing to show dst is
// emptied.
func (p *painter) fit(dst *canvas) error {
	if p.base.w == 0 {
		dst.drop()
		return nil
	}
	return dst.resize(p.base.w, p.base.h)
}

// rasterize draws every line and button label of f into its own mask, once.
func (p *painter) rasterize(f *Frame) error {
	p.texts, p.labels = p.texts[:0], p.labels[:0]
	if f.Empty() {
		return nil
	}
	// Size every mask first: the arena is grown once, so no mask is moved by a later one.
	total := 0
	need := func(t Text) (pxRect, error) {
		r := p.sc.rect(t.Box)
		if t.S == "" || r.empty() {
			return pxRect{}, nil
		}
		n, err := canvasBytes(r.w(), r.h())
		if err != nil {
			return pxRect{}, err
		}
		if total += n / 4; total > maxCanvasBytes {
			return pxRect{}, errFrameSize
		}
		return r, nil
	}
	boxes := p.boxes[:0]
	defer func() { p.boxes = boxes[:0] }()
	for _, t := range f.Texts {
		r, err := need(t)
		if err != nil {
			return err
		}
		boxes = append(boxes, r)
	}
	for _, b := range f.Buttons {
		r, err := need(b.Label)
		if err != nil {
			return err
		}
		boxes = append(boxes, r)
	}
	if cap(p.arena) < total {
		p.arena = make([]byte, total)
	}
	arena := p.arena[:total]
	clear(arena)
	off := 0
	draw := func(t Text, r pxRect) (mask, error) {
		if r.empty() {
			return mask{}, nil
		}
		n := r.w() * r.h()
		m := mask{cov: arena[off : off+n : off+n], w: r.w(), h: r.h()}
		off += n
		if err := p.text.draw(m, t.S, t.Font); err != nil {
			return mask{}, fmt.Errorf("winhud: draw text: %w", err)
		}
		return m, nil
	}
	for i, t := range f.Texts {
		m, err := draw(t, boxes[i])
		if err != nil {
			return err
		}
		p.texts = append(p.texts, m)
	}
	for i, b := range f.Buttons {
		m, err := draw(b.Label, boxes[len(f.Texts)+i])
		if err != nil {
			return err
		}
		p.labels = append(p.labels, m)
	}
	return nil
}

// allocate sizes the base for f and sets up one hover tile per visible button: its target,
// its device rectangle and a buffer of that size. Buffers are reused when they have room.
func (p *painter) allocate(f *Frame) error {
	p.tiles = p.tiles[:0]
	if f.Empty() {
		p.base.drop()
		return nil
	}
	if err := p.base.resize(p.sc.dev(f.W), p.sc.dev(f.H)); err != nil {
		return err
	}
	whole := p.base.bounds()
	for _, b := range f.Buttons {
		at := p.sc.rect(b.Box).intersect(whole)
		if at.empty() {
			continue
		}
		// Grow by reslicing when there is room, so the tile keeps its pixel buffer.
		if len(p.tiles) < cap(p.tiles) {
			p.tiles = p.tiles[:len(p.tiles)+1]
		} else {
			p.tiles = append(p.tiles, hoverTile{})
		}
		tile := &p.tiles[len(p.tiles)-1]
		tile.target, tile.at = b.Target, at
		if err := tile.pix.resize(at.w(), at.h()); err != nil {
			return err
		}
	}
	return nil
}

// render draws f at rest into base and each visible button's hovered look into its tile, from
// the masks rasterize made. The destinations must be exactly as allocate set them up for f; a
// mismatch is an error, never a resize. render changes nothing but the destinations' pixels
// and never allocates.
func (p *painter) render(f *Frame, base *canvas, tiles []hoverTile) error {
	if f.Empty() {
		if base.w != 0 || len(tiles) != 0 {
			return errDstSize
		}
		return nil
	}
	sc := p.sc
	if base.w != sc.dev(f.W) || base.h != sc.dev(f.H) || len(base.pix) != base.w*base.h*4 {
		return errDstSize
	}
	if len(p.texts) != len(f.Texts) || len(p.labels) != len(f.Buttons) {
		return errMasks
	}
	clear(base.pix)
	whole := base.bounds()
	base.fillRoundRect(whole, sc.devf(f.Radius), opaque(f.Plate))
	if f.Border > 0 {
		base.strokeInside(whole, sc.devf(f.Radius), max(1, sc.devf(f.Border)), opaque(f.Hairline))
	}
	if !f.Dot.Empty() {
		base.fillEllipse(sc.rect(f.Dot), opaque(f.DotColor))
	}
	for _, fl := range f.Fills {
		base.fillRoundRect(sc.rect(fl.Box), sc.devf(fl.Radius), opaque(fl.Color))
	}
	for i, t := range f.Texts {
		p.drawText(base, t, p.texts[i], 0, 0)
	}
	j := 0
	for i, b := range f.Buttons {
		at := sc.rect(b.Box).intersect(whole)
		if at.empty() {
			continue
		}
		if j >= len(tiles) || tiles[j].target != b.Target || tiles[j].at != at {
			return errTiles
		}
		tile := &tiles[j].pix
		j++
		// The tile starts as the plate under the button, before the button is drawn on it.
		if err := tile.copyRect(base, at); err != nil {
			return err
		}
		p.drawButton(base, b, b.Fill, p.labels[i], 0, 0)
		p.drawButton(tile, b, b.Hover, p.labels[i], at.x0, at.y0)
	}
	if j != len(tiles) {
		return errTiles
	}
	return nil
}

// drawButton draws b with fill into c, whose top-left is device pixel (ox, oy) of the frame.
func (p *painter) drawButton(c *canvas, b Button, fill style.RGB, label mask, ox, oy int) {
	c.fillRoundRect(shift(p.sc.rect(b.Box), ox, oy), p.sc.devf(b.Radius), opaque(fill))
	p.drawText(c, b.Label, label, ox, oy)
}

// continuedMark is the muted bar in a command box's left inset beside a soft-wrapped line, so
// a wrapped command never reads as two commands.
func continuedMark(box layout.Rect) layout.Rect {
	return layout.Rect{
		X: box.X - boxPadX/2 - style.Space2/2, Y: box.Y + style.Space4,
		W: style.Space2, H: max(style.Space2, box.H-2*style.Space4),
	}
}

func shift(r pxRect, dx, dy int) pxRect { return pxRect{r.x0 - dx, r.y0 - dy, r.x1 - dx, r.y1 - dy} }

// drawText composites one line's mask at its box, clipped to c, with the continuation mark of
// a soft-wrapped command line. (ox, oy) is c's top-left in frame device pixels.
func (p *painter) drawText(c *canvas, t Text, m mask, ox, oy int) {
	if t.Continued {
		c.fillRoundRect(shift(p.sc.rect(continuedMark(t.Box)), ox, oy), p.sc.devf(style.RadiusXS), opaque(style.HUDMuted))
	}
	if m.w == 0 {
		return
	}
	box := shift(p.sc.rect(t.Box), ox, oy)
	c.drawMask(m, box.x0, box.y0, opaque(t.Color))
}

// paint draws the prepared frame into dst, the given button hovered (ActionNone for none).
// dst must be the size fit gave it; every byte is overwritten, so no earlier pixel survives.
// paint reads the painter only and never allocates: a hover change costs one copy.
func (p *painter) paint(dst *canvas, hover Target) error {
	if p.base.w == 0 {
		return errNoFrame
	}
	if dst.w != p.base.w || dst.h != p.base.h || len(dst.pix) != len(p.base.pix) {
		return errDstSize
	}
	copy(dst.pix, p.base.pix)
	if hover.Action == ActionNone {
		return nil
	}
	for i := range p.tiles {
		if p.tiles[i].target == hover {
			dst.put(&p.tiles[i].pix, p.tiles[i].at.x0, p.tiles[i].at.y0)
			return nil
		}
	}
	return nil
}
