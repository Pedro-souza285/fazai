// Package winhud is fazai's HUD on Windows: the dark capsule at the top of the monitor, drawn in
// Go onto layered Win32 surfaces.
//
// The scene files are portable. layout.Present decides what the capsule shows, as it does for
// the GTK HUD; a Composer turns that scene into a Frame: every rectangle, fitted line of text and
// button, in logical pixels, measured once when the scene or the monitor changes. The Win32
// side paints a Frame without measuring and routes clicks through Frame.Hit and Frame.Resolve,
// so what is drawn and what is clickable come from one layout.
//
// From PR #3 (4e23de0): the compact native capsule, rebuilt on the phase 2 layout, style and
// copybook.
package winhud

import (
	"errors"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Font is a type role from the style scale.
type Font uint8

const (
	// FontLabel is the status label, live words, decision title, error, reason and buttons.
	FontLabel Font = iota
	// FontTentative is dictated words not yet settled: FontLabel's size, italic.
	FontTentative
	// FontBody is the assistant reply.
	FontBody
	// FontMeta is the Yolo marker, the step counter, notices and the decision's risk.
	FontMeta
	// FontMono is a decision's exact command or payload.
	FontMono
)

// Spec is the font's size, weight and line height.
func (f Font) Spec() style.TypeSpec {
	switch f {
	case FontBody:
		return style.TypeBody
	case FontMeta:
		return style.TypeMeta
	case FontMono:
		return style.TypeMono
	default:
		return style.TypeStrong
	}
}

// Italic reports the slanted face.
func (f Font) Italic() bool { return f == FontTentative }

// Monospace reports the fixed-pitch face.
func (f Font) Monospace() bool { return f == FontMono }

// Measurer gives one line's advance width in logical pixels at the font's Spec. It must be
// deterministic, never negative and monotone: a prefix is never wider than its string. The
// Win32 side backs it with the monitor's DPI-scaled font and its fallbacks.
type Measurer interface {
	Advance(s string, f Font) int
}

// Bounds is the monitor work area the capsule hangs in, in logical pixels; 0 means unknown.
type Bounds struct {
	W, H int
}

// Action is what a button does.
type Action uint8

const (
	ActionNone Action = iota
	ActionAllow
	ActionDeny
	ActionStop
	ActionResume
	ActionClose
	// ActionPrevious and ActionNext turn a long decision's pages (painter.turnPage).
	ActionPrevious
	ActionNext
)

// Target is a button's meaning. ApprovalID is the question an Allow or Deny answers or whose
// pages Previous and Next turn, bound when the frame was composed; it is empty for every other
// action. Serial tells apart the same button of another page, layout or question: every page
// turn and restart gives a new one, so an earlier press never fits a later button.
type Target struct {
	Action     Action
	ApprovalID string
	Serial     uint64
}

// Text is one line, left-aligned in Box and vertically centred in it. S already fits Box.W at
// Font; the painter clips to Box and never measures. Continued marks a soft break in a
// decision's exact text, which the painter shows (a muted mark in the inset) so a wrapped
// command never reads as two lines.
type Text struct {
	S         string
	Font      Font
	Color     style.RGB
	Box       layout.Rect
	Continued bool
}

// Fill is a rounded rectangle under text: a decision's command box.
type Fill struct {
	Box    layout.Rect
	Radius int
	Color  style.RGB
}

// Button is a clickable control. Label is already centred in Box.
type Button struct {
	Target  Target
	Box     layout.Rect
	Radius  int
	Label   Text
	Primary bool
	Fill    style.RGB // at rest
	Hover   style.RGB // under the pointer, from the first frame it is there
}

// Frame is one prepared capsule in logical pixels, origin at the capsule's top-left. It is
// never changed once composed: a new scene yields a new Frame, so a click is resolved against
// the frame that was on screen.
type Frame struct {
	Scene layout.Scene
	W, H  int

	Radius   int
	Border   int
	Plate    style.RGB
	Hairline style.RGB

	// Dot is the status mark; empty when there is none.
	Dot      layout.Rect
	DotColor style.RGB

	Fills   []Fill
	Texts   []Text
	Buttons []Button
	// Complete is false when a decision is on screen that cannot be shown exactly: a character
	// is replaced or undrawable (as far as its pages were read), or there is no room for it at
	// all. Such a frame offers no Allow.
	Complete bool
	// Page is the page of a decision too long for one, from 1; 0 when there is only one. A
	// paged decision offers Allow once every page was reported on screen
	// (painter.markPresented).
	Page int
}

// Empty reports a hidden capsule: nothing to draw and nothing to click.
func (f *Frame) Empty() bool { return f == nil || f.W <= 0 || f.H <= 0 }

// Hit returns the button under a point in capsule pixels. Edges are half-open, so neighbouring
// buttons never share a pixel and the gaps between them hit nothing. An answer or a page turn
// hits only while its question is the live one on this frame.
func (f *Frame) Hit(x, y int) (Target, bool) {
	if f.Empty() {
		return Target{}, false
	}
	for _, b := range f.Buttons {
		r := b.Box
		if x < r.X || y < r.Y || x >= r.X+r.W || y >= r.Y+r.H {
			continue
		}
		if b.Target.ApprovalID != "" && !f.Scene.Answerable(b.Target.ApprovalID) {
			return Target{}, false
		}
		return b.Target, true
	}
	return Target{}, false
}

// Resolve turns a press and its release into a click. press was hit on the frame shown at
// press time; the release must land on the same target in the frame shown now. A press that
// began on a replaced, answered, expired or paused question never answers anything.
func (f *Frame) Resolve(press Target, x, y int) (Target, bool) {
	if press.Action == ActionNone {
		return Target{}, false
	}
	if t, ok := f.Hit(x, y); ok && t == press {
		return t, true
	}
	return Target{}, false
}

// Answerable reports whether a control bound to question id may answer it on this frame.
func (f *Frame) Answerable(id string) bool { return !f.Empty() && f.Scene.Answerable(id) }

func isAnswer(a Action) bool { return a == ActionAllow || a == ActionDeny }

// Composer keeps the last frame and recomposes only when what the capsule shows or the bounds
// change, or a long decision's page does. An identical update costs one comparison: no
// presenting, measuring or allocating.
type Composer struct {
	m      Measurer
	key    hudmodel.View
	bounds Bounds
	frame  *Frame
	pages  pager
	stale  bool // the pager moved on from frame
}

// errNoMeasurer refuses a missing measurer: frames without one would silently hide the Yolo
// marker.
var errNoMeasurer = errors.New("winhud: no text measurer")

// NewComposer measures with m. A DPI or font change makes a new Composer with a new measurer.
func NewComposer(m Measurer) (*Composer, error) {
	if m == nil {
		return nil, errNoMeasurer
	}
	return &Composer{m: m}, nil
}

// Update returns the frame for v on a monitor of bounds b and whether it differs from the
// previous one. An unchanged frame is the same pointer.
func (c *Composer) Update(v hudmodel.View, b Bounds) (*Frame, bool) {
	k := cacheKey(v)
	if c.frame != nil && !c.stale && k == c.key && b == c.bounds {
		return c.frame, false
	}
	s := layout.Present(v)
	c.pages.bind(v, s.HasApproval)
	f := composeScene(s, v.State, c.m, b, &c.pages)
	c.key, c.bounds, c.frame, c.stale = k, b, &f, false
	return c.frame, true
}

// turnPage moves one page for a live Previous or Next of the current frame, and reports
// whether the next Update composes another page.
func (c *Composer) turnPage(t Target) bool {
	if c.frame.Empty() || c.stale || !c.frame.Answerable(t.ApprovalID) {
		return false
	}
	for _, b := range c.frame.Buttons {
		if b.Target == t && c.pages.turn(t.Action) {
			c.stale = true
			return true
		}
	}
	return false
}

// presented records that f, the current frame, was on screen, and reports whether the next
// Update adds the Allow that was waiting for it.
func (c *Composer) presented(f *Frame) bool {
	if f.Empty() || f != c.frame || c.stale || f.Page == 0 || c.pages.read() {
		return false
	}
	c.pages.present()
	c.stale = c.pages.read() && c.pages.allowable() && f.Answerable(f.Scene.Approval.ID)
	return c.stale
}

// cacheKey is v without the fields that change many times a second while the capsule stays
// the same: the voice level, the next deadline and hover.
func cacheKey(v hudmodel.View) hudmodel.View {
	v.Level = 0
	v.NextDeadline, v.HasDeadline = time.Time{}, false
	v.Hovered = false
	return v
}

// Layout metrics, all style tokens: the CSS button height and paddings, the capsule's row
// inset and label gap.
const (
	padX       = style.RowInset
	gap        = style.LabelGap
	wordsGap   = style.Space4
	buttonH    = style.CloseTarget
	buttonPadX = style.Space12
	boxPadX    = style.Space12
	boxPadY    = style.Space8
	// minLead is the room the label or words keep before the capsule widens for them.
	minLead = style.Space48
)

// composeScene lays a scene out. st is the state it was presented from: Scene carries the
// glow accent, while the native capsule uses the readable dot and text roles. pg is the
// reading state of s's decision, bound to it.
func composeScene(s layout.Scene, st core.State, m Measurer, b Bounds, pg *pager) Frame {
	f := Frame{Scene: s, Complete: true}
	if s.Shape == layout.Hidden {
		return f
	}
	if s.StateClass == "" {
		// A hidden view's Yolo island and the entry show no state: no accent, no Stop.
		st = core.StateIdle
	}
	dotColor, textColor := style.HUDMuted, style.HUDMuted
	if c, ok := style.Accent(st); ok {
		dotColor, textColor = c.Dot, c.Text
	}
	f.Radius, f.Border = style.RadiusCapsule, layout.Border
	f.Plate, f.Hairline, f.DotColor = style.HUDPlate, style.HUDHairline, dotColor

	h := newHeader(s, st, m)
	acts := actionButtons(s, m)
	w := max(layout.Width(s.Shape, b.W), h.width(true), buttonsWidth(acts)+2*padX)
	if b.W > 0 {
		w = min(w, b.W)
	}
	w = max(w, h.yoloW) // only a monitor narrower than the marker itself is exceeded
	f.W = w
	hh := layout.HeaderHeight(s.Shape)
	h.place(&f, w, hh, textColor, m)
	if s.Shape != layout.Panel {
		f.H = layout.Height(s.Shape, 0, b.H)
		return f
	}
	composePanel(&f, s, acts, layout.Border+hh, b.H, m, pg)
	return f
}
