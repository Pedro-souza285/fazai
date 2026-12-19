// Package dots simulates the HUD's lead mark: a compact field of luminous dots lit by a
// braided pair of traces that follow the voice, after Hex's dot scope. It is GTK-free and
// clock-free: the HUD feeds frame deltas and paints the read-only Dots.
//
// The scalar state (voice follower, amplitude spring, braid phases) steps at a fixed 240 Hz
// so motion does not depend on the frame rate. The field itself is lit once per Advance,
// whatever the delta, so a frame's work is bounded: at most maxPending of scalar steps
// plus one pass over the grid.
package dots

import (
	"math"
	"time"
)

// Field geometry in logical px. The field is a small grid that sits at the capsule's lead.
const (
	Columns = 15
	Rows    = 7
	Pitch   = 3.0
	Count   = Columns * Rows

	// Width and Height are the drawn extent, one pitch of margin around the outer dots.
	Width  = (Columns + 1) * Pitch
	Height = (Rows + 1) * Pitch
)

// Mode is what the field says.
type Mode uint8

const (
	// Rest is a dim, flat, still line: idle, waiting and paused.
	Rest Mode = iota
	// Voice follows the level: the braid widens with the voice and its history travels
	// out from the middle, with brighter fresh peaks and a short phosphor trail.
	Voice
	// Work irons the braid flat and sends a glint back and forth along it.
	Work
	// Settle is a calm, brighter flat line for done and error. It stops moving.
	Settle
)

const (
	step       = time.Second / 240
	maxPending = 250 * time.Millisecond
	history    = 256 // samples at 240 Hz, a little over a second

	sub     = 3 // trace samples per column
	samples = (Columns-1)*sub + 1
	search  = 2 // columns either side searched for the nearest trace segment

	historySpeed = 60.0 // px/s the voice travels out from the middle
	helixCycles  = 1.6
	carrierRest  = 0.14 // Hz the braid turns when quiet
	passTime     = 0.9  // s for one glint pass
	headDecay    = 0.15 // s, the fresh peak
	tailDecay    = 0.6  // s, the phosphor trail
	ironTime     = 0.12 // s for the braid to iron flat or unfold
	liveTime     = 0.3  // s for the voice to come alive or go quiet
	flat         = 1e-3 // iron or live this close to rest draws no braid
	settledDelta = 1.0 / 512

	mid       = float64(Rows-1) / 2
	half      = mid - 0.55
	halfWidth = float64(Columns-1) / 2 * Pitch
)

// geometry is the static per-sample layout of the trace, computed once.
type geometry struct {
	x, xn, ends, reach, delay [samples]float64
}

var geo = func() geometry {
	var g geometry
	width := 2 * halfWidth
	for s := range samples {
		x := (float64(s)/sub - float64(Columns-1)/2) * Pitch
		g.x[s] = x
		g.xn[s] = (x + halfWidth) / width
		g.ends[s] = min(smoothstep(-halfWidth-1, -halfWidth+9, x), smoothstep(-halfWidth-1, -halfWidth+9, -x))
		g.reach[s] = 1 - 0.6*smoothstep(6, halfWidth, math.Abs(x))
		g.delay[s] = math.Abs(x) / historySpeed
	}
	return g
}()

// Dot is one dot's paint input: Power is its 0–1 brightness; Fresh is the share of it lit
// this instant rather than by the trail, which the painter shows as a whiter core.
type Dot struct {
	Power float64
	Fresh float64
}

// Field is the simulation. The zero value is not ready; use New.
type Field struct {
	mode    Mode
	reduced bool
	level   float64

	pending time.Duration
	elapsed float64 // s in the current mode, for the glint

	voice    float64 // the level, attack 35 ms, release 95 ms
	envelope float64
	amp      float64
	ampV     float64
	hist     [history]float64
	head     int

	phases  [2]float64
	carrier float64
	live    float64
	iron    float64

	ys     [2][samples]float64
	bright [2][samples]float64
	fresh  [2][Count]float64
	trail  [2][Count]float64
	dots   [Count]Dot
	delta  float64
}

// New returns a field at rest, lit once so the first paint is meaningful.
func New() *Field {
	f := &Field{iron: 1, phases: [2]float64{0.7, 2.9}}
	f.light(step.Seconds())
	return f
}

// SetMode changes what the field says. The trace morphs from its current pose.
func (f *Field) SetMode(m Mode) {
	if f.mode == m {
		return
	}
	f.mode = m
	f.elapsed = 0
	f.delta = 1
}

// Mode reports the current mode.
func (f *Field) Mode() Mode { return f.mode }

// SetLevel feeds the 0–1 voice level. Values outside the range are clamped.
func (f *Field) SetLevel(level float64) {
	if math.IsNaN(level) {
		level = 0
	}
	f.level = min(1, max(0, level))
}

// SetReduced holds the braid and glint still for reduce-motion.
func (f *Field) SetReduced(reduced bool) {
	if f.reduced != reduced {
		f.reduced = reduced
		f.delta = 1
	}
}

// Advance steps the scalar state by dt at a fixed 240 Hz and lights the field once. A long
// stall is capped rather than replayed.
func (f *Field) Advance(dt time.Duration) {
	if dt <= 0 {
		return
	}
	f.pending = min(f.pending+dt, maxPending)
	n := 0
	for f.pending >= step {
		f.pending -= step
		f.step()
		n++
	}
	if n > 0 {
		f.delta = 0
		f.light(float64(n) * step.Seconds())
	}
}

// Dots is the paint input in row-major order. The slice aliases the field: paint must
// only read it, on the same thread that advances the field.
func (f *Field) Dots() []Dot { return f.dots[:] }

// Settled reports that the field has stopped changing and no longer needs frames. A voice
// or (unreduced) working field never settles.
func (f *Field) Settled() bool {
	if f.mode == Voice || (f.mode == Work && !f.reduced) {
		return false
	}
	return f.delta < settledDelta && math.Abs(f.amp) < flat && f.live < flat && f.iron > 1-flat
}

// Center returns the center of dot (column, row) relative to the field's top-left corner.
func Center(column, row int) (x, y float64) {
	return float64(column+1) * Pitch, float64(row+1) * Pitch
}

// step advances the scalar state only: cheap, so a capped stall stays bounded.
func (f *Field) step() {
	h := step.Seconds()
	f.elapsed += h

	voice := f.mode == Voice
	level, target := 0.0, 0.0
	if voice {
		level, target = f.level, 1
	}
	f.voice = follow(f.voice, level, 0.035, 0.095, h)
	f.envelope = follow(f.envelope, f.voice, 0.022, 0.15, h)
	// A springy amplitude gives fresh peaks a little kick without ringing.
	w, z := 2*math.Pi*6.5, 0.52
	f.ampV += (-w*w*(f.amp-f.envelope) - 2*z*w*f.ampV) * h
	f.amp += f.ampV * h
	f.live = follow(f.live, target, liveTime, liveTime, h)
	f.iron = follow(f.iron, 1-target, ironTime, ironTime, h)

	f.head = (f.head + 1) % history
	f.hist[f.head] = max(0, f.amp) * f.live

	if !f.reduced {
		fast := 0.6 + 1.1*min(1, f.envelope*1.6)
		f.phases[0] = math.Mod(f.phases[0]+h*2*math.Pi*1.25*fast, 2*math.Pi)
		f.phases[1] = math.Mod(f.phases[1]+h*2*math.Pi*1.85*fast, 2*math.Pi)
		f.carrier = math.Mod(f.carrier+h*2*math.Pi*(carrierRest+0.22*f.envelope), 2*math.Pi)
	}
}

// past reads the amplitude delay seconds ago.
func (f *Field) past(delay float64) float64 {
	d := min(delay/step.Seconds(), history-2)
	i := int(d)
	k := d - float64(i)
	a := (f.head - i + history) % history
	b := (a - 1 + history) % history
	return f.hist[a]*(1-k) + f.hist[b]*k
}

// glint is the working light at x: a bump that passes back and forth over the line.
func (f *Field) glint(x float64) float64 {
	if f.mode != Work {
		return 0
	}
	if f.reduced {
		return 0.35
	}
	p := math.Mod(f.elapsed, 2*passTime) / passTime
	if p > 1 {
		p = 2 - p
	}
	front := -halfWidth + 2*halfWidth*(0.5-0.5*math.Cos(math.Pi*p))
	// The glint swells in over a quarter second so a new state never pops.
	return smoothstep(0, 0.25, f.elapsed) * bump(x-front, 5)
}

// restLight is the line's brightness when nothing else lights it.
func (f *Field) restLight() float64 {
	switch f.mode {
	case Settle:
		return 0.7
	case Work:
		return 0.4
	default:
		return 0.32
	}
}

// trace lays out both traces. An ironed, quiet field is a flat line, so its braid is not
// evaluated at all.
func (f *Field) trace() {
	rest := f.restLight()
	if f.iron > 1-flat && f.live < flat {
		for s := range samples {
			b := rest + f.glint(geo.x[s])
			f.ys[0][s], f.ys[1][s] = mid, mid
			f.bright[0][s], f.bright[1][s] = b, b
		}
		return
	}
	open := 1 - f.iron
	swing := (0.35 + 0.25*f.live) * 0.75
	for k := range 2 {
		sign := 1.0
		if k == 1 {
			sign = -1
		}
		for s := range samples {
			xn, ends, reach := geo.xn[s], geo.ends[s], geo.reach[s]
			a := f.past(geo.delay[s])
			spread := a * (0.5*math.Sin(2*math.Pi*1.4*xn-f.phases[k]) + 0.3*math.Sin(2*math.Pi*2.4*xn-f.phases[1-k]))
			helix := (swing + half*0.55*a*reach) * math.Sin(2*math.Pi*helixCycles*xn-f.carrier)
			y := half * math.Tanh((helix+half*0.7*spread*reach)/half) * ends * open
			f.ys[k][s] = mid - sign*y
			lit := (0.3 + 0.7*min(1, a*1.8)) * (0.45 + 0.55*ends) * open
			f.bright[k][s] = max(lit, rest*f.iron) + f.glint(geo.x[s])
		}
	}
}

// light lights every dot from the traces, decaying the phosphor over h seconds.
func (f *Field) light(h float64) {
	f.trace()
	headKeep := math.Exp(-h / headDecay)
	tailKeep := math.Exp(-h / tailDecay)
	if f.mode == Rest || f.mode == Settle {
		// A still line keeps no trail of its own movement.
		tailKeep = headKeep
	}
	const dx = 1.0 / sub
	maxDelta := 0.0
	for i := range Columns {
		s0 := max(0, (i-search)*sub)
		s1 := min(samples-1, (i+search)*sub)
		for j := range Rows {
			n := j*Columns + i
			var lit [2]float64
			now, total := 0.0, 0.0
			for k := range 2 {
				best, nearest := math.MaxFloat64, i*sub
				for s := s0; s < s1; s++ {
					ay := f.ys[k][s]
					dy := f.ys[k][s+1] - ay
					px := float64(i) - float64(s)*dx
					py := float64(j) - ay
					t := min(1, max(0, (px*dx+py*dy)/(dx*dx+dy*dy)))
					ex, ey := px-t*dx, py-t*dy
					if d2 := ex*ex + ey*ey; d2 < best {
						best, nearest = d2, s
					}
				}
				b := f.bright[k][nearest]
				onBeam := math.Exp(-best / 0.25)
				instant := min(1.2, onBeam+0.4*math.Exp(-math.Sqrt(best)/0.8)) * b
				core := onBeam * b
				f.fresh[k][n] = max(f.fresh[k][n]*headKeep, core)
				f.trail[k][n] = max(f.trail[k][n]*tailKeep, core)
				lit[k] = max(instant, f.fresh[k][n], 0.55*f.trail[k][n])
				now += instant
				total += lit[k]
			}
			power := min(1, max(0, 1-(1-min(1, lit[0]))*(1-min(1, lit[1]))))
			fresh := min(1, now/max(total, 1e-4))
			d := &f.dots[n]
			maxDelta = max(maxDelta, math.Abs(d.Power-power))
			d.Power, d.Fresh = power, fresh
		}
	}
	f.delta = max(f.delta, maxDelta)
}

func follow(value, target, rise, fall, h float64) float64 {
	t := fall
	if target > value {
		t = rise
	}
	return value + (target-value)*(1-math.Exp(-h/t))
}

func smoothstep(a, b, x float64) float64 {
	t := min(1, max(0, (x-a)/(b-a)))
	return t * t * (3 - 2*t)
}

func bump(d, w float64) float64 {
	return math.Exp(-(d / w) * (d / w))
}
