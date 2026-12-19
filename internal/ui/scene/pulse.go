package scene

import (
	"slices"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Pulse timing and size from docs/design.md: the ring grows from 0 to PulseRadius and fades over
// PulseDuration. Every kind uses the same envelope; the ~300 ms lead before the click is the
// backend's, which calls Pulse that much earlier.
const (
	PulseRadius   = 28.0
	PulseDuration = 450 * time.Millisecond
)

// Ring is one frame sample of a pulse on one output, in surface-local coordinates.
type Ring struct {
	Kind   core.PulseKind
	X, Y   float64
	Radius float64 // 0 → PulseRadius
	Alpha  float64 // 1 → 0
}

type pulse struct {
	at    desktop.Point
	kind  core.PulseKind
	start time.Time
	// still holds the radius at PulseRadius; hold keeps alpha up until a plain closing fade.
	// See SetReduced.
	still, hold bool
}

// ringSrc is a pulse already clipped to one output and translated to its coordinates, so a frame
// only has to evaluate the time envelope.
type ringSrc struct {
	kind        core.PulseKind
	x, y        float64
	start       time.Time
	still, hold bool
}

// addRings files p under every output its full ring (plus StrokePad) reaches.
func (m *Model) addRings(p pulse) {
	for _, o := range m.outputs {
		if circleTouches(o.Logical, p.at, PulseRadius+StrokePad) {
			l := shiftPoint(p.at, o.Logical)
			m.rings[o.Name] = append(m.rings[o.Name], ringSrc{kind: p.kind, x: l.X, y: l.Y, start: p.start, still: p.still, hold: p.hold})
		}
	}
}

func validPulseKind(k core.PulseKind) bool {
	switch k {
	case core.PulseClick, core.PulseDouble, core.PulseRight, core.PulseDrag, core.PulseScroll, core.PulseType:
		return true
	}
	return false
}

// Pulse starts a ring at p. start is taken by the caller when Pulse was requested, so the
// animation does not lose the time the call spent queued for the GTK thread. It reports false for
// a non-finite point or unknown kind. Pulses do not change the draw lists or Version.
func (m *Model) Pulse(p desktop.Point, kind core.PulseKind, start time.Time) bool {
	if !p.Finite() || !validPulseKind(kind) {
		return false
	}
	pl := pulse{at: p, kind: kind, start: start, still: m.reduced, hold: m.reduced}
	m.pulses = append(m.pulses, pl)
	m.addRings(pl)
	return true
}

// RingCap is the most rings Rings can append for one output right now: the number of live pulses.
// A caller that sizes its buffer with it before each frame never makes Rings allocate.
func (m *Model) RingCap() int { return len(m.pulses) }

// Rings appends the pulse rings visible on output at now to dst and returns it, without allocating
// when cap(dst)-len(dst) >= RingCap. A pulse is on every output its full ring (plus StrokePad)
// reaches, so one on a seam is drawn on both sides; positions are not clamped. Clipping happens
// when the pulse starts or the layout changes, so a frame only evaluates the envelope. Pulses that
// have not started or have finished are skipped.
func (m *Model) Rings(output string, now time.Time, dst []Ring) []Ring {
	for _, r := range m.rings[output] {
		el := now.Sub(r.start)
		if el < 0 || el >= PulseDuration {
			continue
		}
		radius, alpha := envelope(el, r.still, r.hold)
		dst = append(dst, Ring{Kind: r.kind, X: r.x, Y: r.y, Radius: radius, Alpha: alpha})
	}
	return dst
}

// dropFinishedPulses removes pulses that ended by now, in place and from every output's rings, and
// returns the earliest end among those still live.
func (m *Model) dropFinishedPulses(now time.Time) (earliest time.Time, ok bool) {
	m.pulses = slices.DeleteFunc(m.pulses, func(p pulse) bool { return !now.Before(p.start.Add(PulseDuration)) })
	for _, p := range m.pulses {
		if end := p.start.Add(PulseDuration); !ok || end.Before(earliest) {
			earliest, ok = end, true
		}
	}
	for name, rs := range m.rings {
		m.rings[name] = slices.DeleteFunc(rs, func(r ringSrc) bool { return !now.Before(r.start.Add(PulseDuration)) })
	}
	return earliest, ok
}
