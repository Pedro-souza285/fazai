package scene

import (
	"slices"
	"strings"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Color is an annotation's role colour; the renderer maps it to the palette.
type Color uint8

const (
	ColorAccent Color = iota
	ColorWarn
	ColorOk
)

// Item is one annotation as a surface draws it. Geometry is in the surface's own logical
// coordinates (desktop logical minus the output origin) and is deliberately not clamped: a shape
// spanning two outputs keeps its full extent on both, and Cairo's clip does the cutting.
type Item struct {
	ID    string
	Kind  core.AnnotationKind // circle, rect, arrow or label; highlights live in DrawList.Holes
	Color Color
	Rect  desktop.Rect  // circle, rect
	From  desktop.Point // arrow tail, label anchor
	To    desktop.Point // arrow tip
	// HeadL and HeadR are the arrow's barb tips, precomputed from From and To.
	HeadL, HeadR desktop.Point
	Text         string // label
}

// DrawList is everything static to paint on one output. It is immutable: the Model builds a new
// one on change and leaves the old one to the renderer that may still be drawing it, so a pointer
// that is unchanged since the last frame means nothing static changed.
type DrawList struct {
	Output string
	Scale  float64 // physical pixels per logical pixel, for snapping only; geometry is logical
	Items  []Item  // in the order they were added
	// Dim is set when any highlight exists, on every output, even where its hole is elsewhere.
	Dim bool
	// Holes are the highlight cut-outs that overlap this output, to be left undimmed.
	Holes []desktop.Rect
}

type entry struct {
	item    Item      // desktop logical coordinates
	expires time.Time // zero = until cleared or reset
}

// Model is the scene: annotations and pulses in desktop logical space, clipped per output.
// It is not safe for concurrent use.
type Model struct {
	outputs []desktop.Output
	lists   []*DrawList    // parallel to outputs
	index   map[string]int // output name → position in outputs and lists
	entries []entry
	pulses  []pulse              // desktop coordinates, kept so a new layout can re-clip them
	rings   map[string][]ringSrc // output name → live pulses touching it, surface-local
	version uint64
	reduced bool // reduced motion, see SetReduced; a setting, so Reset keeps it
}

// New returns an empty Model with no outputs.
func New() *Model { return &Model{} }

// Version changes whenever a draw list is rebuilt; it does not change for pulses.
func (m *Model) Version() uint64 { return m.version }

// SetOutputs replaces the output layout (hotplug, mode or scale change). Output names are the
// unique, stable keys the canvases are registered under. Annotations live in desktop space, so
// they re-clip onto whatever the new layout is. Outputs with no area are ignored.
func (m *Model) SetOutputs(outs []desktop.Output) {
	m.outputs = m.outputs[:0]
	m.index = make(map[string]int, len(outs))
	for _, o := range outs {
		if o.Name == "" || o.Logical.Empty() || !rectFinite(o.Logical) {
			continue
		}
		m.index[o.Name] = len(m.outputs)
		m.outputs = append(m.outputs, o)
	}
	m.rings = make(map[string][]ringSrc, len(m.outputs))
	for _, p := range m.pulses {
		m.addRings(p)
	}
	m.rebuild()
}

// List returns the static draw list for an output, or nil when the output is unknown.
func (m *Model) List(output string) *DrawList {
	if i, ok := m.index[output]; ok {
		return m.lists[i]
	}
	return nil
}

func colorOf(s string) Color {
	switch s {
	case "warn":
		return ColorWarn
	case "ok":
		return ColorOk
	}
	return ColorAccent // "accent", "" and anything unknown
}

// Add shows a under id, replacing any annotation already using that id, and reports whether it was
// valid. now starts the TTL; a TTL of 0 lasts until Clear or Reset. Invalid annotations are
// ignored: an empty id or label text, an unknown kind, a negative TTL, non-finite coordinates, an
// empty rect for circle, rect and highlight, or an arrow whose tail and tip coincide.
func (m *Model) Add(id string, a core.Annotation, now time.Time) bool {
	if id == "" || a.TTL < 0 {
		return false
	}
	e := entry{item: Item{ID: id, Kind: a.Kind, Color: colorOf(a.Color)}}
	switch a.Kind {
	case core.AnnCircle, core.AnnRect, core.AnnHighlight:
		if !rectFinite(a.Rect) || a.Rect.Empty() {
			return false
		}
		e.item.Rect = a.Rect
	case core.AnnArrow:
		if !a.From.Finite() || !a.To.Finite() {
			return false
		}
		l, r, ok := arrowHead(a.From, a.To)
		if !ok {
			return false
		}
		e.item.From, e.item.To, e.item.HeadL, e.item.HeadR = a.From, a.To, l, r
	case core.AnnLabel:
		if !a.From.Finite() || strings.TrimSpace(a.Text) == "" {
			return false
		}
		e.item.From, e.item.Text = a.From, a.Text
	default:
		return false
	}
	if a.TTL > 0 {
		e.expires = now.Add(a.TTL)
	}
	for i := range m.entries {
		if m.entries[i].item.ID == id {
			m.entries[i] = e
			m.rebuild()
			return true
		}
	}
	m.entries = append(m.entries, e)
	m.rebuild()
	return true
}

// Clear removes the annotation with id, or every annotation when id is "". Pulses are untouched.
// Unknown ids are a no-op.
func (m *Model) Clear(id string) {
	n := len(m.entries)
	if id == "" {
		clear(m.entries) // drop the label text and ids the backing array would keep alive
		m.entries = m.entries[:0]
	} else {
		m.entries = slices.DeleteFunc(m.entries, func(e entry) bool { return e.item.ID == id })
	}
	if len(m.entries) != n {
		m.rebuild()
	}
}

// Reset clears annotations and pulses, for the end of a turn or a conversation reset.
func (m *Model) Reset() {
	m.Clear("")
	clear(m.pulses)
	m.pulses = m.pulses[:0]
	for name, rs := range m.rings {
		clear(rs)
		m.rings[name] = rs[:0]
	}
}

// Tick drops annotations whose TTL has run out and pulses that have finished, as of now. It is
// expiry bookkeeping, not a frame tick: the caller schedules it at the returned deadline (and
// samples pulses with Rings on its own frame clock), so an idle scene costs no wakeups. changed
// reports that the draw lists were rebuilt; next is the earliest time anything else expires, or
// the zero time when the scene is static.
func (m *Model) Tick(now time.Time) (next time.Time, changed bool) {
	n := len(m.entries)
	m.entries = slices.DeleteFunc(m.entries, func(e entry) bool {
		return !e.expires.IsZero() && !now.Before(e.expires)
	})
	changed = len(m.entries) != n
	for _, e := range m.entries {
		if !e.expires.IsZero() && (next.IsZero() || e.expires.Before(next)) {
			next = e.expires
		}
	}
	if changed {
		m.rebuild()
	}
	if end, ok := m.dropFinishedPulses(now); ok && (next.IsZero() || end.Before(next)) {
		next = end
	}
	return next, changed
}

// rebuild recomputes every output's draw list from entries.
func (m *Model) rebuild() {
	m.version++
	m.lists = make([]*DrawList, len(m.outputs))
	for i, o := range m.outputs {
		dl := &DrawList{Output: o.Name, Scale: o.Scale}
		pad := inflate(o.Logical, StrokePad)
		for _, e := range m.entries {
			it := e.item
			switch it.Kind {
			case core.AnnHighlight:
				dl.Dim = true
				if overlaps(o.Logical, it.Rect) {
					dl.Holes = append(dl.Holes, shiftRect(it.Rect, o.Logical))
				}
			case core.AnnCircle, core.AnnRect:
				if overlaps(pad, it.Rect) {
					dl.Items = append(dl.Items, it.shifted(o.Logical))
				}
			case core.AnnArrow:
				if segmentHits(pad, it.From, it.To) || segmentHits(pad, it.To, it.HeadL) ||
					segmentHits(pad, it.To, it.HeadR) {
					dl.Items = append(dl.Items, it.shifted(o.Logical))
				}
			case core.AnnLabel:
				// A label belongs to the one output holding its anchor, even if its bubble
				// overhangs a seam: drawing it twice would double its translucent plate.
				if home, ok := desktop.OutputAt(m.outputs, it.From); ok && home.Name == o.Name {
					dl.Items = append(dl.Items, it.shifted(o.Logical))
				}
			}
		}
		m.lists[i] = dl
	}
}

func shiftRect(r, origin desktop.Rect) desktop.Rect {
	return desktop.Rect{X: r.X - origin.X, Y: r.Y - origin.Y, W: r.W, H: r.H}
}

func shiftPoint(p desktop.Point, origin desktop.Rect) desktop.Point {
	return desktop.Point{X: p.X - origin.X, Y: p.Y - origin.Y}
}

// shifted translates an item from desktop to surface-local coordinates.
func (it Item) shifted(origin desktop.Rect) Item {
	it.Rect = shiftRect(it.Rect, origin)
	it.From, it.To = shiftPoint(it.From, origin), shiftPoint(it.To, origin)
	it.HeadL, it.HeadR = shiftPoint(it.HeadL, origin), shiftPoint(it.HeadR, origin)
	return it
}
