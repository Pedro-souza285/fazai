package style

import (
	"math"
	"testing"
	"time"
)

func TestSpecMapsDurationAndBounce(t *testing.T) {
	for _, tc := range []struct {
		spec      Spec
		wantOmega float64
		wantZeta  float64
	}{
		{Spec{250 * time.Millisecond, 0}, 2 * math.Pi / 0.25, 1.0},
		{Spec{300 * time.Millisecond, 0.15}, 2 * math.Pi / 0.3, 0.85},
		{Spec{300 * time.Millisecond, -0.2}, 2 * math.Pi / 0.3, 1.2},
	} {
		if got := tc.spec.omega(); math.Abs(got-tc.wantOmega) > 1e-9 {
			t.Errorf("%+v omega = %v, want %v", tc.spec, got, tc.wantOmega)
		}
		if got := tc.spec.zeta(); math.Abs(got-tc.wantZeta) > 1e-9 {
			t.Errorf("%+v zeta = %v, want %v", tc.spec, got, tc.wantZeta)
		}
	}
}

func TestMotionTokens(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  time.Duration
		want time.Duration
	}{
		{"Morph duration", Morph.Duration, 300 * time.Millisecond},
		{"Reduced duration", Reduced.Duration, 160 * time.Millisecond},
		{"ExitFade", ExitFade, 120 * time.Millisecond},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if Morph.Bounce != 0.15 || Reduced.Bounce != 0 {
		t.Errorf("bounce tokens = %v/%v, want 0.15/0", Morph.Bounce, Reduced.Bounce)
	}
}

// The closed-form propagator must satisfy the semigroup property: two half-steps equal one
// full step, in every damping regime. This is what makes trajectories frame-rate proof.
func TestSpringStepIsFrameRateIndependent(t *testing.T) {
	for _, spec := range []Spec{
		{250 * time.Millisecond, 0},
		Morph,
		{350 * time.Millisecond, -0.25},
		Reduced,
	} {
		split := Spring{X: -2.5, V: 4.0, Target: 6.0}
		direct := split
		split.Step(spec, 13*time.Millisecond)
		split.Step(spec, 21*time.Millisecond)
		direct.Step(spec, 34*time.Millisecond)
		if math.Abs(split.X-direct.X) > 2e-9 {
			t.Errorf("%+v position: split %v, direct %v", spec, split.X, direct.X)
		}
		if math.Abs(split.V-direct.V) > 2e-9 {
			t.Errorf("%+v velocity: split %v, direct %v", spec, split.V, direct.V)
		}
	}
}

// The same total time fed in different frame slices must land on the same pose.
func TestSpringChangingFrameIntervals(t *testing.T) {
	run := func(dts ...time.Duration) Spring {
		s := SpringAt(0)
		for _, dt := range dts {
			s.StepTo(1, Morph, dt)
		}
		return s
	}
	steps := func(n int, total time.Duration) []time.Duration {
		dts := make([]time.Duration, n)
		for i := range dts {
			dts[i] = total / time.Duration(n)
		}
		return dts
	}
	a := run(steps(30, time.Second/2)...)                // 30 equal frames
	b := run(steps(60, time.Second/2)...)                // 60 equal frames
	c := run(200*time.Millisecond, 300*time.Millisecond) // two uneven frames
	for i, s := range []Spring{b, c} {
		if math.Abs(a.X-s.X) > 1e-6 || math.Abs(a.V-s.V) > 1e-5 {
			t.Errorf("trajectory %d diverged: (%v, %v) vs (%v, %v)", i, s.X, s.V, a.X, a.V)
		}
	}
}

func TestSpringEndpoint(t *testing.T) {
	s := SpringAt(0)
	s.StepTo(42, Morph, time.Second)
	for i := 0; i < 60; i++ {
		s.Step(Morph, 50*time.Millisecond)
	}
	if !s.Settled(Morph, 1e-3) {
		t.Fatalf("not settled after 4 s: x=%v v=%v", s.X, s.V)
	}
	if math.Abs(s.X-42) > 1e-3 {
		t.Errorf("endpoint x = %v, want 42", s.X)
	}
}

// Retargeting mid-flight must keep the pose and momentum: a spring heading somewhere that
// is sent back still travels forward a little before returning.
func TestSpringRetargetKeepsMomentum(t *testing.T) {
	s := SpringAt(0)
	s.StepTo(1, Morph, 80*time.Millisecond)
	pos, vel := s.X, s.V
	if pos <= 0.1 || pos >= 0.9 || vel <= 0.5 {
		t.Fatalf("expected mid-flight pose, got x=%v v=%v", pos, vel)
	}
	s.StepTo(0, Morph, time.Millisecond)
	if s.X <= pos {
		t.Errorf("retarget lost momentum: x went %v -> %v in 1 ms", pos, s.X)
	}
}

// Bounce must overshoot; a zero-bounce spec starting at rest must not.
func TestSpringBounceOvershootsAndCriticalDoesNot(t *testing.T) {
	bouncy := SpringAt(0)
	maxX := 0.0
	for i := 0; i < 240; i++ {
		bouncy.StepTo(1, Morph, 5*time.Millisecond)
		maxX = math.Max(maxX, bouncy.X)
	}
	if maxX <= 1.0 {
		t.Errorf("Morph never overshot: max x = %v", maxX)
	}

	crit := SpringAt(0)
	maxX = 0
	for i := 0; i < 240; i++ {
		crit.StepTo(1, Reduced, 5*time.Millisecond)
		maxX = math.Max(maxX, crit.X)
	}
	if maxX > 1.0+1e-9 {
		t.Errorf("Reduced overshot: max x = %v", maxX)
	}
}

func TestSpringIgnoresBadDeltas(t *testing.T) {
	s := Spring{X: 0.5, V: 1.5, Target: 2}
	before := s
	for _, dt := range []time.Duration{0, -time.Second, time.Duration(math.MaxInt64)} {
		s.Step(Morph, dt)
		if dt != time.Duration(math.MaxInt64) && s != before {
			t.Errorf("dt %v moved the spring to %+v", dt, s)
		}
	}
	// A huge finite step must stay finite and land near the target.
	if math.IsNaN(s.X) || math.IsInf(s.X, 0) {
		t.Errorf("huge dt corrupted pose: %+v", s)
	}
}

func TestFadeIsMonotoneAndExact(t *testing.T) {
	for _, tc := range []struct {
		from, to float64
		dur      time.Duration
	}{
		{0, 1, Morph.Duration},
		{1, 0, ExitFade},
		{0.3, 0.9, Reduced.Duration},
	} {
		f := NewFade(tc.from, tc.to, tc.dur)
		prev := f.Value()
		if math.Abs(prev-tc.from) > 1e-12 {
			t.Errorf("%+v starts at %v, want %v", tc, prev, tc.from)
		}
		dir := math.Copysign(1, tc.to-tc.from)
		for f.Advance(tc.dur / 20); !f.Done(); f.Advance(tc.dur / 20) {
			v := f.Value()
			if (v-prev)*dir < -1e-12 {
				t.Fatalf("%+v went backwards: %v -> %v", tc, prev, v)
			}
			prev = v
		}
		if end := f.Value(); math.Abs(end-tc.to) > 1e-12 {
			t.Errorf("%+v ends at %v, want %v", tc, end, tc.to)
		}
	}
}

// Interrupting a fade must continue from the value on screen, inside its endpoints.
func TestFadeRetargetsFromCurrentPose(t *testing.T) {
	f := NewFade(0, 1, Morph.Duration)
	f.Advance(100 * time.Millisecond)
	mid := f.Value()
	if mid <= 0 || mid >= 1 {
		t.Fatalf("expected partial fade, got %v", mid)
	}
	f.Retarget(0)
	if got := f.Value(); math.Abs(got-mid) > 1e-12 {
		t.Errorf("retarget snapped: %v -> %v", mid, got)
	}
	for f.Advance(20 * time.Millisecond); !f.Done(); f.Advance(20 * time.Millisecond) {
		if v := f.Value(); v < -1e-9 || v > mid+1e-9 {
			t.Fatalf("retargeted fade left its endpoints: %v outside [0, %v]", v, mid)
		}
	}
	if v := f.Value(); math.Abs(v) > 1e-12 {
		t.Errorf("retargeted fade ended at %v, want 0", v)
	}
}

func TestFadeEdgeCases(t *testing.T) {
	f := NewFade(0.2, 0.8, 0)
	if !f.Done() || f.Value() != 0.8 || f.Progress() != 1 {
		t.Errorf("zero-duration fade = %+v, want finished at 0.8", f)
	}
	f = NewFade(0, 1, time.Second)
	f.Advance(-time.Second)
	if f.Elapsed != 0 {
		t.Errorf("negative dt moved elapsed to %v", f.Elapsed)
	}
	f.Advance(2 * time.Second)
	if v := f.Value(); v != 1 {
		t.Errorf("overshot the end: %v", v)
	}
}
