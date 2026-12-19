package layout

import (
	"math"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// settleEps is how close, in px and opacity, a pose must be to its target to stop ticking.
const settleEps = 0.25

// overshootRoom is extra stage room for the spring's small overshoot, so the window is
// resized once per morph rather than on every frame of the bounce.
const overshootRoom = 4

// Pose is the capsule's animated size and opacity. Size morphs on the Morph spring (or
// jumps under reduced motion); opacity fades monotonically. Every retarget continues from
// the current pose, so an interrupted morph never snaps.
type Pose struct {
	W, H    style.Spring
	Opacity style.Fade
	Reduced bool

	shown  bool
	stageW int
	stageH int
}

// Show retargets to a visible capsule of w×h. fresh starts from a small seed at the lead,
// the way the capsule grows out of nothing; otherwise it morphs from where it is.
func (p *Pose) Show(w, h int, fresh bool) {
	tw, th := float64(w), float64(h)
	if fresh || !p.shown && p.Opacity.Value() <= 0 {
		seed := float64(style.IslandH)
		p.W.Jump(min(seed, tw))
		p.H.Jump(min(seed, th))
		p.Opacity = style.NewFade(0, 0, 0)
	}
	if p.Reduced {
		p.W.Jump(tw)
		p.H.Jump(th)
	}
	p.W.Target, p.H.Target = tw, th
	if !p.shown || p.Opacity.To != 1 {
		p.Opacity.Retarget(1)
		p.Opacity.Dur = p.fadeIn()
	}
	p.shown = true
	p.restage()
}

// Hide fades out over the exit fade, keeping the current size.
func (p *Pose) Hide() {
	if !p.shown {
		return
	}
	p.shown = false
	p.Opacity.Retarget(0)
	p.Opacity.Dur = style.ExitFade
	if p.Reduced {
		p.Opacity.Dur = style.Reduced.Duration
	}
}

// Shown reports the intended visibility.
func (p *Pose) Shown() bool { return p.shown }

// Gone reports that a hidden pose has finished fading and the surface may unmap.
func (p *Pose) Gone() bool { return !p.shown && p.Opacity.Done() }

func (p *Pose) fadeIn() time.Duration {
	if p.Reduced {
		return style.Reduced.Duration
	}
	return style.Morph.Duration
}

// Step advances the pose by one frame interval.
func (p *Pose) Step(dt time.Duration) {
	spec := style.Morph
	if p.Reduced {
		spec = style.Reduced
	}
	p.W.Step(spec, dt)
	p.H.Step(spec, dt)
	p.Opacity.Advance(dt)
	if p.settledSize() {
		p.W.Jump(p.W.Target)
		p.H.Jump(p.H.Target)
		p.restage()
	}
}

func (p *Pose) settledSize() bool {
	spec := style.Morph
	if p.Reduced {
		spec = style.Reduced
	}
	return p.W.Settled(spec, settleEps) && p.H.Settled(spec, settleEps)
}

// Settled reports that nothing is moving and the frame clock can stop.
func (p *Pose) Settled() bool {
	return p.settledSize() && p.Opacity.Done()
}

// Size is the capsule's current outer size, whole px, never beyond the stage.
func (p *Pose) Size() (w, h int) {
	w = min(p.stageW, max(0, int(math.Round(p.W.X))))
	h = min(p.stageH, max(0, int(math.Round(p.H.X))))
	return w, h
}

// Stage is the room the window reserves for the capsule during this morph: the larger of
// where it is and where it is going, plus overshoot. It changes when a morph starts and
// when it settles, never per frame.
func (p *Pose) Stage() (w, h int) { return p.stageW, p.stageH }

func (p *Pose) restage() {
	if p.settledSize() {
		p.stageW = int(math.Ceil(p.W.Target))
		p.stageH = int(math.Ceil(p.H.Target))
		return
	}
	p.stageW = stageFor(p.W)
	p.stageH = stageFor(p.H)
}

// stageFor is the most a spring can reach in this morph: past both ends by the distance
// its outward momentum carries it (about v/ω for a damped spring), plus bounce room.
func stageFor(s style.Spring) int {
	omega := 2 * math.Pi / style.Morph.Duration.Seconds()
	carry := max(0, s.V) / omega
	return int(math.Ceil(max(s.X+carry, s.Target))) + overshootRoom
}

// Tint crossfades the lead mark's color between states over the morph duration.
type Tint struct {
	from, to style.RGB
	fade     style.Fade
}

// NewTint rests at c.
func NewTint(c style.RGB) Tint {
	return Tint{from: c, to: c, fade: style.NewFade(1, 1, 0)}
}

// Set heads for c from the color on screen now.
func (t *Tint) Set(c style.RGB, reduced bool) {
	if c == t.to {
		return
	}
	t.from = t.Color()
	t.to = c
	d := style.Morph.Duration
	if reduced {
		d = style.Reduced.Duration
	}
	t.fade = style.NewFade(0, 1, d)
}

// Jump snaps to c (a fresh show starts in its own color).
func (t *Tint) Jump(c style.RGB) { *t = NewTint(c) }

// Advance accumulates frame time.
func (t *Tint) Advance(dt time.Duration) { t.fade.Advance(dt) }

// Done reports the crossfade has finished.
func (t *Tint) Done() bool { return t.fade.Done() }

// Color is the color on screen now.
func (t *Tint) Color() style.RGB {
	k := t.fade.Value()
	mix := func(a, b uint8) uint8 {
		return uint8(math.Round(float64(a) + (float64(b)-float64(a))*k))
	}
	return style.RGB{R: mix(t.from.R, t.to.R), G: mix(t.from.G, t.to.G), B: mix(t.from.B, t.to.B)}
}
