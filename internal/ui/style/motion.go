package style

import (
	"math"
	"time"
)

// Motion durations and specs. The HUD drives them from its frame clock; nothing here reads
// a clock, so every trajectory is a deterministic function of the fed deltas. Turn-level
// display timings (done, error) live in hudmodel; the click pulse lives in the overlay.
const (
	// ExitFade is the hide crossfade.
	ExitFade = 120 * time.Millisecond
)

// Spec is a spring specification: a duration and a bounce, mapped like SwiftUI
// (ω = 2π / duration, ζ = 1 − bounce).
type Spec struct {
	Duration time.Duration
	Bounce   float64
}

var (
	// Morph is the HUD family's spring: width, walls and scale coming in, changing and
	// going, with a little bounce.
	Morph = Spec{Duration: 300 * time.Millisecond, Bounce: 0.15}
	// Reduced is what replaces Morph when reduce-motion is on: short, no bounce.
	Reduced = Spec{Duration: 160 * time.Millisecond, Bounce: 0}
)

func (s Spec) omega() float64 {
	d := s.Duration.Seconds()
	if d < 0.01 {
		d = 0.01
	}
	return 2 * math.Pi / d
}

func (s Spec) zeta() float64 {
	return math.Max(0, 1-s.Bounce)
}

const criticalDampingTolerance = 1e-4

// Spring is the exact analytical state of a damped harmonic oscillator. It never
// integrates numerically: stepping is a closed-form evaluation, so trajectories are
// identical at any frame rate and unconditionally stable for any dt.
type Spring struct {
	X      float64 // current value
	V      float64 // current velocity, in X per second
	Target float64
}

// SpringAt returns a spring resting at x.
func SpringAt(x float64) Spring {
	return Spring{X: x, Target: x}
}

// Jump snaps to x and clears velocity (first paint, reduce motion).
func (s *Spring) Jump(x float64) {
	s.X, s.V, s.Target = x, 0, x
}

// StepTo retargets to target, keeping the current pose and momentum, then advances by dt.
func (s *Spring) StepTo(target float64, spec Spec, dt time.Duration) {
	s.Target = target
	s.Step(spec, dt)
}

// Step advances the spring toward its target by dt. Non-positive or non-finite dt is a
// no-op, so odd frame clocks cannot corrupt the pose.
func (s *Spring) Step(spec Spec, dt time.Duration) {
	t := dt.Seconds()
	if t <= 0 || math.IsInf(t, 0) || math.IsNaN(t) {
		return
	}
	omega, zeta := spec.omega(), spec.zeta()
	x0, v0 := s.X-s.Target, s.V

	if zeta < 1-criticalDampingTolerance { // underdamped: the bounce
		decay := zeta * omega
		omegaD := omega * math.Sqrt(1-zeta*zeta)
		exp := math.Exp(-decay * t)
		sin, cos := math.Sincos(omegaD * t)
		sinOverD := sin / omegaD
		s.X = s.Target + exp*(x0*(cos+decay*sinOverD)+v0*sinOverD)
		s.V = exp * (-x0*omega*omega*sinOverD + v0*(cos-decay*sinOverD))
		return
	}
	// Critically damped (also used as the stable limit for ζ ≥ 1).
	exp := math.Exp(-omega * t)
	c := v0 + omega*x0
	s.X = s.Target + (x0+c*t)*exp
	s.V = (v0 - omega*c*t) * exp
}

// Settled reports whether the spring is within eps of its target in both displacement and
// ω-scaled velocity — the point where the UI can stop ticking.
func (s *Spring) Settled(spec Spec, eps float64) bool {
	return math.Abs(s.X-s.Target) <= eps && math.Abs(s.V) <= eps*spec.omega()
}

// Fade is a monotonic opacity transition driven by accumulated frame time. Opacity must
// never overshoot, so it is not a spring: Value moves From → To through a smoothstep of the
// elapsed fraction, always inside [From, To].
type Fade struct {
	From, To float64
	Dur      time.Duration
	Elapsed  time.Duration
}

// NewFade returns a fade over dur starting at from and heading for to.
func NewFade(from, to float64, dur time.Duration) Fade {
	return Fade{From: from, To: to, Dur: dur}
}

// Retarget heads the fade for to starting from the current value, so an interrupted
// transition continues from the pose on screen instead of snapping.
func (f *Fade) Retarget(to float64) {
	f.From = f.Value()
	f.To = to
	f.Elapsed = 0
}

// Advance accumulates frame time.
func (f *Fade) Advance(dt time.Duration) {
	if dt > 0 {
		f.Elapsed += dt
	}
}

// Progress is the elapsed fraction in 0..1.
func (f Fade) Progress() float64 {
	if f.Dur <= 0 {
		return 1
	}
	p := float64(f.Elapsed) / float64(f.Dur)
	return min(1, max(0, p))
}

// Value is the faded value at the current elapsed time.
func (f Fade) Value() float64 {
	return f.From + (f.To-f.From)*smoothstep(f.Progress())
}

// Done reports whether the fade has reached its end.
func (f Fade) Done() bool { return f.Dur <= 0 || f.Elapsed >= f.Dur }

// smoothstep eases 0..1 with zero slope at both ends; it is monotonic, which is what keeps
// a retargeted fade inside its endpoints.
func smoothstep(t float64) float64 {
	return t * t * (3 - 2*t)
}
