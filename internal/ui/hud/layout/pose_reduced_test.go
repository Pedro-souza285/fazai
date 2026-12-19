package layout_test

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

func remaining(p *layout.Pose) time.Duration { return p.Opacity.Dur - p.Opacity.Elapsed }

// Switching on mid-morph ends the spring on the spot: the capsule is at its target size,
// with a stage that fits it exactly, and nothing about the size is left to tick.
func TestSetReducedMidMorphJumpsToTarget(t *testing.T) {
	var p layout.Pose
	p.Show(240, 40, true)
	run(&p, time.Second)
	p.Show(390, 300, false)
	run(&p, 100*time.Millisecond)
	if w, h := p.Size(); w == 390 && h == 300 {
		t.Fatal("control: the morph already settled before switching")
	}

	p.SetReduced(true)
	if !p.Reduced {
		t.Fatal("the pose does not hold the setting")
	}
	if w, h := p.Size(); w != 390 || h != 300 {
		t.Fatalf("size after switching on = %d×%d, want the target", w, h)
	}
	if sw, sh := p.Stage(); sw != 390 || sh != 300 {
		t.Fatalf("stage after switching on = %d×%d, want the capsule exactly", sw, sh)
	}
	if !p.Settled() || !p.Shown() {
		t.Fatalf("settled %v shown %v, want a shown capsule at rest", p.Settled(), p.Shown())
	}
	p.Step(frame)
	if w, h := p.Size(); w != 390 || h != 300 {
		t.Fatalf("size moved after the switch: %d×%d", w, h)
	}
}

// A fade in progress keeps going from the opacity on screen, in the same direction, and is
// done within the reduced fade.
func TestSetReducedMidFadeInContinuesShort(t *testing.T) {
	var p layout.Pose
	p.Show(390, 120, true)
	p.Step(50 * time.Millisecond)
	v0 := p.Opacity.Value()
	if v0 <= 0 || v0 >= 1 || remaining(&p) <= style.Reduced.Duration {
		t.Fatalf("control: opacity %v with %v left", v0, remaining(&p))
	}

	p.SetReduced(true)
	if p.Opacity.Value() != v0 || p.Opacity.To != 1 {
		t.Fatalf("switching on moved the fade: %v → %v toward %v", v0, p.Opacity.Value(), p.Opacity.To)
	}
	if left := remaining(&p); left > style.Reduced.Duration || left <= 0 {
		t.Fatalf("fade left after switching on = %v, want at most %v", left, style.Reduced.Duration)
	}
	if w, h := p.Size(); w != 390 || h != 120 {
		t.Fatalf("size = %d×%d, want the target at once", w, h)
	}
	prev := v0
	for range 20 {
		p.Step(frame)
		v := p.Opacity.Value()
		if v < prev {
			t.Fatalf("opacity fell from %v to %v while fading in", prev, v)
		}
		prev = v
	}
	if !p.Settled() || p.Opacity.Value() < 1-1e-12 {
		t.Fatalf("settled %v opacity %v after the reduced fade", p.Settled(), p.Opacity.Value())
	}
}

// A fade out already shorter than the reduced fade is not stretched, and the capsule still
// leaves.
func TestSetReducedMidFadeOutNeverLengthens(t *testing.T) {
	var p layout.Pose
	p.Show(240, 40, true)
	run(&p, time.Second)
	p.Hide()
	p.Step(30 * time.Millisecond)
	v0, left := p.Opacity.Value(), remaining(&p)

	p.SetReduced(true)
	if p.Shown() || p.Opacity.Value() != v0 || p.Opacity.To != 0 || remaining(&p) != left {
		t.Fatalf("shown %v opacity %v→%v to %v left %v→%v, want the fade untouched",
			p.Shown(), v0, p.Opacity.Value(), p.Opacity.To, left, remaining(&p))
	}
	p.Step(left)
	if !p.Gone() {
		t.Fatal("the capsule did not leave")
	}
}

func TestSetReducedTwiceDoesNotRestartTheFade(t *testing.T) {
	var p layout.Pose
	p.Show(390, 120, true)
	p.Step(50 * time.Millisecond)
	p.SetReduced(true)
	p.Step(40 * time.Millisecond)
	v, el := p.Opacity.Value(), p.Opacity.Elapsed
	p.SetReduced(true)
	if p.Opacity.Value() != v || p.Opacity.Elapsed != el {
		t.Fatalf("a repeated switch restarted the fade: %v/%v → %v/%v", v, el, p.Opacity.Value(), p.Opacity.Elapsed)
	}
}

// Switching off moves nothing now; the next morph springs again.
func TestSetReducedOffDoesNotJumpAndMorphsSpringAgain(t *testing.T) {
	p := layout.Pose{Reduced: true}
	p.Show(240, 40, true)
	p.Step(80 * time.Millisecond)
	v0 := p.Opacity.Value()

	p.SetReduced(false)
	if p.Reduced {
		t.Fatal("the pose still holds reduced")
	}
	if w, h := p.Size(); w != 240 || h != 40 || p.Opacity.Value() != v0 {
		t.Fatalf("switching off moved the pose: %d×%d opacity %v→%v", w, h, v0, p.Opacity.Value())
	}
	run(&p, time.Second)

	p.Show(390, 300, false)
	p.Step(frame)
	if w, h := p.Size(); w <= 240 || w >= 390 || h <= 40 || h >= 300 {
		t.Fatalf("after switching off the morph jumped: %d×%d", w, h)
	}
}

func TestSetReducedWhileGoneOnlyStores(t *testing.T) {
	var p layout.Pose
	p.SetReduced(true)
	if !p.Gone() || p.Shown() || !p.Settled() {
		t.Fatalf("gone %v shown %v settled %v, want an untouched hidden pose", p.Gone(), p.Shown(), p.Settled())
	}
	p.Show(390, 120, true)
	if w, h := p.Size(); w != 390 || h != 120 || p.Opacity.Dur != style.Reduced.Duration {
		t.Fatalf("show after switching = %d×%d fade %v, want reduced", w, h, p.Opacity.Dur)
	}
	p.SetReduced(false)
	p.Hide()
	run(&p, style.ExitFade+frame)
	if !p.Gone() {
		t.Fatal("not gone after the normal exit fade")
	}
	p.SetReduced(true)
	if !p.Gone() {
		t.Fatal("switching while gone brought the capsule back")
	}
}
