package scene

import (
	"math"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// reducedHold is how long a reduced ring holds full alpha before its plain fade, which is the
// shared reduced-motion token.
var reducedHold = PulseDuration - style.Reduced.Duration

func oneRing(t *testing.T, m *Model, at time.Duration) Ring {
	t.Helper()
	got := ringsAt(m, "A", t0.Add(at))
	if len(got) != 1 {
		t.Fatalf("rings at %v = %+v, want one", at, got)
	}
	return got[0]
}

// ringByX picks the ring centred at x, so a sample does not depend on which others are live.
func ringByX(t *testing.T, rings []Ring, x float64) Ring {
	t.Helper()
	for _, r := range rings {
		if r.X == x {
			return r
		}
	}
	t.Fatalf("no ring at x=%v in %+v", x, rings)
	return Ring{}
}

// control is a model that never reduces, holding the same pulse: the normal envelope to
// compare against without restating its formula.
func control(at float64, start time.Time) *Model {
	m := newModel()
	m.Pulse(pt(at, 100), core.PulseClick, start)
	return m
}

func near(a, b float64) bool { return math.Abs(a-b) <= 1e-9 }

func TestReducedPulseHoldsRadiusThenFades(t *testing.T) {
	for _, kind := range allPulseKinds {
		t.Run(string(kind), func(t *testing.T) {
			m := newModel()
			m.SetReduced(true)
			m.Pulse(pt(100, 100), kind, t0)

			prev := 2.0
			for el := time.Duration(0); el < PulseDuration; el += 10 * time.Millisecond {
				r := oneRing(t, m, el)
				if r.Radius != PulseRadius || r.Kind != kind || r.X != 100 || r.Y != 100 {
					t.Fatalf("at %v: %+v, want a still ring of radius %v at (100,100)", el, r, PulseRadius)
				}
				switch {
				case el <= reducedHold && r.Alpha != 1:
					t.Fatalf("at %v: alpha %v, want 1 during the hold", el, r.Alpha)
				case el > reducedHold && !(r.Alpha < prev):
					t.Fatalf("at %v: alpha %v after %v, want a strictly falling fade", el, r.Alpha, prev)
				case r.Alpha <= 0 || r.Alpha > 1:
					t.Fatalf("at %v: alpha %v out of range", el, r.Alpha)
				}
				prev = r.Alpha
			}
			// The backend pulses ~300 ms before the input lands: the ring is still plain there.
			if a := oneRing(t, m, 300*time.Millisecond).Alpha; a < 0.9 {
				t.Errorf("alpha at the input lead = %v, want >= 0.9", a)
			}
			if a := oneRing(t, m, reducedHold+style.Reduced.Duration/2).Alpha; !near(a, 0.5) {
				t.Errorf("alpha halfway through the fade = %v, want a linear 0.5", a)
			}
			if a := oneRing(t, m, PulseDuration-time.Millisecond).Alpha; a > 0.01 {
				t.Errorf("alpha 1 ms before the end = %v, want nearly gone", a)
			}
			if got := ringsAt(m, "A", t0.Add(PulseDuration)); len(got) != 0 {
				t.Errorf("ring at the end = %+v, want none", got)
			}
		})
	}
}

func TestReducedKeepsPulseLifetimeAndDeadlines(t *testing.T) {
	m := newModel()
	m.SetReduced(true)
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	if next, changed := m.Tick(t0); changed || !next.Equal(t0.Add(PulseDuration)) || m.RingCap() != 1 {
		t.Fatalf("next=%v changed=%v cap=%d, want the normal pulse end", next, changed, m.RingCap())
	}
	if next, _ := m.Tick(t0.Add(PulseDuration)); !next.IsZero() || m.RingCap() != 0 {
		t.Fatalf("next=%v cap=%d after the end", next, m.RingCap())
	}
}

// Switching on mid-ring stops the radius on the next sample and leaves the ring's own fade
// alone: alpha never jumps back up to a hold.
func TestReducedOnMidPulseStopsRadiusKeepsAlpha(t *testing.T) {
	m := newModel()
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	ctl := control(100, t0)
	before := oneRing(t, m, 200*time.Millisecond)
	if before.Radius >= PulseRadius {
		t.Fatalf("control: normal ring at 200ms already at full radius: %+v", before)
	}
	next, _ := m.Tick(t0.Add(200 * time.Millisecond))

	m.SetReduced(true)
	after := oneRing(t, m, 200*time.Millisecond)
	if after.Radius != PulseRadius || after.Alpha != before.Alpha {
		t.Fatalf("same instant after switching on = %+v, want radius %v and alpha %v", after, PulseRadius, before.Alpha)
	}
	late := oneRing(t, m, 300*time.Millisecond)
	if want := oneRing(t, ctl, 300*time.Millisecond).Alpha; late.Radius != PulseRadius || late.Alpha != want {
		t.Fatalf("at 300ms = %+v, want radius %v and the normal alpha %v", late, PulseRadius, want)
	}
	if again, _ := m.Tick(t0.Add(200 * time.Millisecond)); !again.Equal(next) {
		t.Fatalf("switching on moved the pulse end from %v to %v", next, again)
	}

	// A layout change re-clips the ring; it stays still.
	m.SetOutputs(layout())
	if r := oneRing(t, m, 250*time.Millisecond); r.Radius != PulseRadius {
		t.Fatalf("after hotplug the in-flight ring moves again: %+v", r)
	}

	// A pulse started now is a reduced one, with its hold; the first ring has ended by then.
	start := t0.Add(200 * time.Millisecond)
	m.Pulse(pt(110, 100), core.PulseClick, start)
	held := ringByX(t, ringsAt(m, "A", start.Add(reducedHold)), 110)
	if held.Radius != PulseRadius || held.Alpha != 1 {
		t.Fatalf("new pulse while reduced at the end of its hold = %+v, want held and still", held)
	}
}

// Switching off keeps every ring already on screen steady: none shrinks back to a growing
// radius and a held ring keeps its hold. Only pulses started afterwards grow again.
func TestReducedOffMidPulseKeepsRingsSteady(t *testing.T) {
	m := newModel()
	m.Pulse(pt(100, 100), core.PulseClick, t0) // normal, then stilled
	m.SetReduced(true)
	m.Pulse(pt(110, 100), core.PulseClick, t0.Add(100*time.Millisecond)) // reduced
	m.SetReduced(false)
	late := t0.Add(200 * time.Millisecond)
	m.Pulse(pt(120, 100), core.PulseClick, late) // normal

	at := t0.Add(250 * time.Millisecond)
	got := ringsAt(m, "A", at)
	if len(got) != 3 {
		t.Fatalf("rings = %+v, want three", got)
	}
	stilled, held, fresh := ringByX(t, got, 100), ringByX(t, got, 110), ringByX(t, got, 120)
	if want := ringByX(t, ringsAt(control(100, t0), "A", at), 100); stilled.Radius != PulseRadius || stilled.Alpha != want.Alpha {
		t.Errorf("stilled ring after switching off = %+v, want still at full radius on its normal alpha %v", stilled, want.Alpha)
	}
	if held.Radius != PulseRadius || held.Alpha != 1 {
		t.Errorf("reduced ring after switching off = %+v, want still and held", held)
	}
	want := ringByX(t, ringsAt(control(120, late), "A", at), 120)
	if !near(fresh.Radius, want.Radius) || !near(fresh.Alpha, want.Alpha) || fresh.Radius >= PulseRadius {
		t.Errorf("new ring after switching off = %+v, want the normal envelope %+v", fresh, want)
	}
}

func TestReducedOffRestoresTheNormalEnvelope(t *testing.T) {
	m := newModel()
	m.SetReduced(true)
	m.SetReduced(false)
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	ctl := control(100, t0)
	for el := time.Duration(0); el < PulseDuration; el += 10 * time.Millisecond {
		if got, want := oneRing(t, m, el), oneRing(t, ctl, el); got != want {
			t.Fatalf("at %v = %+v, want the normal %+v", el, got, want)
		}
	}
}

func TestReducedSurvivesReset(t *testing.T) {
	m := newModel()
	m.SetReduced(true)
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	m.Reset()
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	if r := oneRing(t, m, 0); r.Radius != PulseRadius {
		t.Fatalf("after Reset = %+v, want the setting kept", r)
	}
}

func TestReducedRingsAndSwitchingDoNotAllocate(t *testing.T) {
	m := newModel()
	for i, k := range allPulseKinds {
		if i == 3 {
			m.SetReduced(true)
		}
		m.Pulse(pt(float64(-20+i*10), 50), k, t0)
	}
	now := t0.Add(100 * time.Millisecond)
	dst := make([]Ring, 0, m.RingCap())
	if allocs := testing.AllocsPerRun(100, func() { dst = m.Rings("A", now, dst[:0]) }); allocs != 0 {
		t.Errorf("Rings with mixed rings allocates %v times on a warm buffer", allocs)
	}
	on := false
	if allocs := testing.AllocsPerRun(100, func() { on = !on; m.SetReduced(on) }); allocs != 0 {
		t.Errorf("SetReduced allocates %v times", allocs)
	}
	if n := len(m.Rings("A", now, dst[:0])); n != len(allPulseKinds) {
		t.Fatalf("drew %d rings, want %d", n, len(allPulseKinds))
	}
}

func TestReducedLeavesStaticListsAlone(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "r", rect(10, 10, 5, 5))
	la, v := list(t, m, "A"), m.Version()
	m.SetReduced(true)
	m.SetReduced(false)
	if m.List("A") != la || m.Version() != v {
		t.Fatal("switching reduced motion rebuilt the static lists")
	}
}
