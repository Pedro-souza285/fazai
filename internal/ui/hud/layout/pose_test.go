package layout_test

import (
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

const frame = time.Second / 60

func run(p *layout.Pose, d time.Duration) {
	for t := time.Duration(0); t < d; t += frame {
		p.Step(frame)
	}
}

func TestFreshShowGrowsFromTheSeedAndFadesIn(t *testing.T) {
	var p layout.Pose
	if !p.Gone() {
		t.Fatal("a new pose should start gone")
	}
	p.Show(360, 44, true)
	if w, h := p.Size(); w != style.IslandH || h != style.IslandH {
		t.Fatalf("fresh size = %d×%d, want the %d seed", w, h, style.IslandH)
	}
	if p.Opacity.Value() != 0 {
		t.Fatalf("fresh opacity = %v, want 0", p.Opacity.Value())
	}
	if sw, sh := p.Stage(); sw < 360 || sh < 44 {
		t.Fatalf("stage = %d×%d, want room for the target", sw, sh)
	}
	run(&p, time.Second)
	if w, h := p.Size(); w != 360 || h != 44 {
		t.Fatalf("settled size = %d×%d", w, h)
	}
	if !p.Settled() || p.Opacity.Value() != 1 {
		t.Fatalf("settled %v opacity %v", p.Settled(), p.Opacity.Value())
	}
	if sw, sh := p.Stage(); sw != 360 || sh != 44 {
		t.Fatalf("settled stage = %d×%d, want the capsule exactly", sw, sh)
	}
}

func TestStageHoldsStillDuringAMorph(t *testing.T) {
	var p layout.Pose
	p.Show(240, 40, true)
	run(&p, time.Second)
	p.Show(390, 200, false)
	sw, sh := p.Stage()
	for range 10 {
		p.Step(frame)
		if w, h := p.Stage(); (w != sw || h != sh) && !p.Settled() {
			t.Fatalf("stage moved mid-morph: %d×%d → %d×%d", sw, sh, w, h)
		}
		if w, h := p.Size(); w > sw || h > sh {
			t.Fatalf("size %d×%d outside stage %d×%d", w, h, sw, sh)
		}
	}
}

func TestInterruptedMorphContinuesFromCurrentPose(t *testing.T) {
	var p layout.Pose
	p.Show(240, 40, true)
	run(&p, time.Second)
	p.Show(390, 300, false)
	run(&p, 100*time.Millisecond)
	w0, h0 := p.Size()
	if w0 <= 240 || w0 >= 390 || h0 <= 40 || h0 >= 300 {
		t.Fatalf("mid-morph size %d×%d not between endpoints", w0, h0)
	}
	p.Show(240, 40, false) // retarget back before settling
	p.Step(frame)
	w1, h1 := p.Size()
	if abs(w1-w0) > 40 || abs(h1-h0) > 60 {
		t.Fatalf("retarget snapped: %d×%d → %d×%d", w0, h0, w1, h1)
	}
	run(&p, time.Second)
	if w, h := p.Size(); w != 240 || h != 40 {
		t.Fatalf("final = %d×%d", w, h)
	}
}

func TestHideFadesOutThenGoneAndReshowMidFadeDoesNotSnap(t *testing.T) {
	var p layout.Pose
	p.Show(240, 40, true)
	run(&p, time.Second)
	p.Hide()
	if p.Gone() {
		t.Fatal("gone before the fade")
	}
	p.Step(style.ExitFade / 2)
	mid := p.Opacity.Value()
	if mid <= 0 || mid >= 1 {
		t.Fatalf("mid-fade opacity = %v", mid)
	}
	p.Show(240, 40, false)
	if p.Opacity.Value() != mid {
		t.Fatalf("reshow jumped opacity %v → %v", mid, p.Opacity.Value())
	}
	if w, _ := p.Size(); w != 240 {
		t.Fatalf("reshow mid-fade moved size to %d", w)
	}
	p.Hide()
	run(&p, style.ExitFade+frame)
	if !p.Gone() || p.Opacity.Value() != 0 {
		t.Fatalf("after exit fade: gone %v opacity %v", p.Gone(), p.Opacity.Value())
	}
}

func TestOpacityIsMonotoneUnderChangingFrameIntervals(t *testing.T) {
	var p layout.Pose
	p.Show(240, 40, true)
	prev := -1.0
	for i, dt := range []time.Duration{0, 3 * time.Millisecond, 33 * time.Millisecond, 7 * time.Millisecond, 100 * time.Millisecond, 16 * time.Millisecond, time.Second} {
		p.Step(dt)
		v := p.Opacity.Value()
		if v < prev || v < 0 || v > 1 {
			t.Fatalf("frame %d opacity %v after %v", i, v, prev)
		}
		prev = v
	}
}

func TestReducedMotionJumpsSizeAndFadesShort(t *testing.T) {
	p := layout.Pose{Reduced: true}
	p.Show(390, 120, true)
	if w, h := p.Size(); w != 390 || h != 120 {
		t.Fatalf("reduced size = %d×%d, want the target at once", w, h)
	}
	if p.Opacity.Dur != style.Reduced.Duration {
		t.Fatalf("reduced fade = %v", p.Opacity.Dur)
	}
	run(&p, style.Reduced.Duration+frame)
	if !p.Settled() {
		t.Fatal("reduced pose did not settle")
	}
}

func TestTintCrossfadesAndRetargetsFromScreen(t *testing.T) {
	red, blue, green := style.RGB{R: 255}, style.RGB{B: 255}, style.RGB{G: 255}
	tint := layout.NewTint(red)
	if tint.Color() != red || !tint.Done() {
		t.Fatalf("rest = %v", tint.Color())
	}
	tint.Set(blue, false)
	tint.Advance(style.Morph.Duration / 2)
	mid := tint.Color()
	if mid == red || mid == blue {
		t.Fatalf("mid crossfade = %v", mid)
	}
	tint.Set(green, false)
	if got := tint.Color(); got != mid {
		t.Fatalf("retarget snapped from %v to %v", mid, got)
	}
	tint.Advance(style.Morph.Duration)
	if tint.Color() != green || !tint.Done() {
		t.Fatalf("end = %v", tint.Color())
	}
	tint.Jump(red)
	if tint.Color() != red || !tint.Done() {
		t.Fatalf("jump = %v", tint.Color())
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
