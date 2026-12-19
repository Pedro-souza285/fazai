package scene

import (
	"math"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

var allPulseKinds = []core.PulseKind{
	core.PulseClick, core.PulseDouble, core.PulseRight, core.PulseDrag, core.PulseScroll, core.PulseType,
}

func pt(x, y float64) desktop.Point { return desktop.Point{X: x, Y: y} }

func ringsAt(m *Model, output string, now time.Time) []Ring {
	return m.Rings(output, now, nil)
}

func TestPulseRejectsInvalid(t *testing.T) {
	m := newModel()
	if m.Pulse(pt(math.NaN(), 5), core.PulseClick, t0) {
		t.Error("accepted a NaN point")
	}
	if m.Pulse(pt(5, math.Inf(-1)), core.PulseClick, t0) {
		t.Error("accepted an infinite point")
	}
	if m.Pulse(pt(5, 5), "wiggle", t0) || m.Pulse(pt(5, 5), "", t0) {
		t.Error("accepted an unknown kind")
	}
	if m.RingCap() != 0 {
		t.Errorf("RingCap = %d after only rejected pulses", m.RingCap())
	}
	for _, k := range allPulseKinds {
		if !m.Pulse(pt(5, 5), k, t0) {
			t.Errorf("rejected kind %s", k)
		}
	}
	if m.RingCap() != len(allPulseKinds) {
		t.Errorf("RingCap = %d, want %d", m.RingCap(), len(allPulseKinds))
	}
}

func TestRingEnvelope(t *testing.T) {
	for _, kind := range allPulseKinds {
		t.Run(string(kind), func(t *testing.T) {
			m := newModel()
			m.Pulse(pt(100, 100), kind, t0)

			if got := ringsAt(m, "A", t0.Add(-time.Nanosecond)); len(got) != 0 {
				t.Errorf("ring before its start: %+v", got)
			}
			got := ringsAt(m, "A", t0)
			if len(got) != 1 || got[0].Kind != kind || got[0].X != 100 || got[0].Y != 100 ||
				got[0].Radius != 0 || got[0].Alpha != 1 {
				t.Errorf("ring at start = %+v, want a point at (100,100) with radius 0 and alpha 1", got)
			}
			// Halfway: ease-out cubic radius 28·(1-0.5³), linear fade.
			got = ringsAt(m, "A", t0.Add(PulseDuration/2))
			if len(got) != 1 || math.Abs(got[0].Radius-24.5) > 1e-9 || math.Abs(got[0].Alpha-0.5) > 1e-9 {
				t.Errorf("ring at 225 ms = %+v, want radius 24.5 alpha 0.5", got)
			}
			// One tick before the end it is nearly gone; at the end it is gone, double included.
			if got = ringsAt(m, "A", t0.Add(PulseDuration-time.Millisecond)); len(got) != 1 {
				t.Errorf("ring at 449 ms = %+v, want one", got)
			}
			if got = ringsAt(m, "A", t0.Add(PulseDuration)); len(got) != 0 {
				t.Errorf("ring at 450 ms = %+v, want none", got)
			}
		})
	}
}

func TestRingGrowsAndFadesMonotonically(t *testing.T) {
	m := newModel()
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	prev := Ring{Radius: -1, Alpha: 2}
	for el := time.Duration(0); el < PulseDuration; el += 10 * time.Millisecond {
		got := ringsAt(m, "A", t0.Add(el))
		if len(got) != 1 {
			t.Fatalf("no ring at %v", el)
		}
		r := got[0]
		if r.Radius < prev.Radius || r.Alpha > prev.Alpha {
			t.Fatalf("at %v: radius %v alpha %v after radius %v alpha %v", el, r.Radius, r.Alpha, prev.Radius, prev.Alpha)
		}
		if r.Radius > PulseRadius || r.Alpha <= 0 || r.Alpha > 1 {
			t.Fatalf("at %v: radius %v alpha %v out of range", el, r.Radius, r.Alpha)
		}
		prev = r
	}
}

func TestRingUsesTheCallersStartTime(t *testing.T) {
	// The caller stamped t0 before the GTK queue ran; when the pulse is first sampled 300 ms
	// later it is already 2/3 of the way, not starting over.
	m := newModel()
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	got := ringsAt(m, "A", t0.Add(300*time.Millisecond))
	want := PulseRadius * (1 - math.Pow(1.0/3, 3))
	if len(got) != 1 || math.Abs(got[0].Radius-want) > 1e-9 {
		t.Fatalf("ring = %+v, want radius %v", got, want)
	}
}

func TestRingPositionAcrossOutputs(t *testing.T) {
	cases := []struct {
		name string
		at   desktop.Point
		want map[string]desktop.Point // output → surface-local centre; absent = no ring
	}{
		{"negative origin", pt(-1000, 100), map[string]desktop.Point{"C": pt(280, 100)}},
		{"second output offset", pt(2000, 300), map[string]desktop.Point{"B": pt(80, 100)}},
		{"on the seam", pt(-5, 50), map[string]desktop.Point{"C": pt(1275, 50), "A": pt(-5, 50)}},
		{"pad edge: disc 36 px from A is tangent", pt(-36, 50), map[string]desktop.Point{"C": pt(1244, 50)}},
		{"one hair inside A's reach", pt(-35.9, 50), map[string]desktop.Point{"C": pt(1244.1, 50), "A": pt(-35.9, 50)}},
		{"gap, far from every output", pt(-500, 1100), nil},
		{"offscreen is accepted, drawn nowhere", pt(9999, 9999), nil},
		{"A|B seam above B reaches only A", pt(1915, 50), map[string]desktop.Point{"A": pt(1915, 50)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel()
			if !m.Pulse(tc.at, core.PulseClick, t0) {
				t.Fatal("Pulse rejected a finite point; desktop input is never clamped or refused here")
			}
			for _, name := range []string{"A", "B", "C"} {
				got := ringsAt(m, name, t0.Add(100*time.Millisecond))
				want, ok := tc.want[name]
				if !ok {
					if len(got) != 0 {
						t.Errorf("output %s has ring %+v, want none", name, got)
					}
					continue
				}
				if len(got) != 1 || math.Abs(got[0].X-want.X) > 1e-9 || got[0].Y != want.Y {
					t.Errorf("output %s ring = %+v, want centre %+v", name, got, want)
				}
			}
		})
	}
}

func TestRingsAppendsAndIgnoresUnknownOutput(t *testing.T) {
	m := newModel()
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	keep := Ring{Kind: "sentinel"}
	got := m.Rings("A", t0, []Ring{keep})
	if len(got) != 2 || got[0] != keep || got[1].Kind != core.PulseClick {
		t.Errorf("Rings = %+v, want the existing element kept and one appended", got)
	}
	if got := m.Rings("nope", t0, []Ring{keep}); len(got) != 1 || got[0] != keep {
		t.Errorf("unknown output changed dst: %+v", got)
	}
}

func TestTickDropsFinishedPulses(t *testing.T) {
	m := newModel()
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	m.Pulse(pt(200, 200), core.PulseDouble, t0.Add(100*time.Millisecond))

	next, changed := m.Tick(t0.Add(PulseDuration - time.Nanosecond))
	if changed || !next.Equal(t0.Add(PulseDuration)) || m.RingCap() != 2 {
		t.Fatalf("before first end: next=%v changed=%v cap=%d", next, changed, m.RingCap())
	}
	next, changed = m.Tick(t0.Add(PulseDuration))
	if changed || !next.Equal(t0.Add(100*time.Millisecond+PulseDuration)) || m.RingCap() != 1 {
		t.Fatalf("at first end: next=%v changed=%v cap=%d", next, changed, m.RingCap())
	}
	next, changed = m.Tick(t0.Add(100*time.Millisecond + PulseDuration))
	if changed || !next.IsZero() || m.RingCap() != 0 {
		t.Fatalf("at second end: next=%v changed=%v cap=%d", next, changed, m.RingCap())
	}
}

func TestTickNextIsEarliestOfAnnotationsAndPulses(t *testing.T) {
	m := newModel()
	a := rect(10, 10, 5, 5)
	a.TTL = 200 * time.Millisecond
	mustAdd(t, m, "r", a)
	m.Pulse(pt(100, 100), core.PulseClick, t0)
	if next, _ := m.Tick(t0); !next.Equal(t0.Add(200 * time.Millisecond)) {
		t.Fatalf("next = %v, want the annotation's expiry", next)
	}
	if next, changed := m.Tick(t0.Add(200 * time.Millisecond)); !changed || !next.Equal(t0.Add(PulseDuration)) {
		t.Fatalf("next = %v changed = %v, want the pulse's end after the annotation expired", next, changed)
	}
}

func TestRingOnlyTicksDoNotChurnStaticLists(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "r", rect(10, 10, 5, 5))
	listA, listB, v := list(t, m, "A"), list(t, m, "B"), m.Version()

	for i := range 5 {
		m.Pulse(pt(float64(100+i), 100), allPulseKinds[i], t0.Add(time.Duration(i)*50*time.Millisecond))
	}
	for el := time.Duration(0); el <= time.Second; el += 16 * time.Millisecond {
		m.Rings("A", t0.Add(el), make([]Ring, 0, m.RingCap()))
		if _, changed := m.Tick(t0.Add(el)); changed {
			t.Fatalf("a pulse-only tick at %v reported the static lists changed", el)
		}
		if m.List("A") != listA || m.List("B") != listB || m.Version() != v {
			t.Fatalf("a pulse-only tick at %v replaced the static lists", el)
		}
	}
	if m.RingCap() != 0 {
		t.Errorf("pulses outlived their duration: %d", m.RingCap())
	}
}

func TestRingsDoNotAllocateOnAWarmBuffer(t *testing.T) {
	m := newModel()
	for i, k := range allPulseKinds {
		m.Pulse(pt(float64(-20+i*10), 50), k, t0) // all near the C|A seam, so both outputs draw them
	}
	now := t0.Add(100 * time.Millisecond)

	dst := make([]Ring, 0, m.RingCap())
	for _, name := range []string{"A", "C"} {
		if n := len(m.Rings(name, now, dst[:0])); n != len(allPulseKinds) {
			t.Fatalf("output %s drew %d rings, want %d", name, n, len(allPulseKinds))
		}
		if allocs := testing.AllocsPerRun(100, func() { dst = m.Rings(name, now, dst[:0]) }); allocs != 0 {
			t.Errorf("Rings(%s) allocates %v times on a warm buffer", name, allocs)
		}
	}
	if cap(dst) != m.RingCap() {
		t.Errorf("Rings grew the buffer sized by RingCap: cap %d, RingCap %d", cap(dst), m.RingCap())
	}

	// Control: the measurement does see allocation when the buffer is cold.
	if allocs := testing.AllocsPerRun(10, func() { _ = m.Rings("A", now, nil) }); allocs == 0 {
		t.Error("AllocsPerRun did not notice a cold buffer allocating; the zero above proves nothing")
	}
}

func TestHotplugDuringPulsesReclipsCachedRings(t *testing.T) {
	m := newModel()
	m.Pulse(pt(-5, 50), core.PulseClick, t0) // on the C|A seam
	now := t0.Add(100 * time.Millisecond)
	centres := func(name string) []Ring { return ringsAt(m, name, now) }
	only := func(name string, wantX, wantY float64) {
		t.Helper()
		got := centres(name)
		if len(got) != 1 || got[0].X != wantX || got[0].Y != wantY {
			t.Fatalf("output %s rings = %+v, want one at (%v,%v)", name, got, wantX, wantY)
		}
	}
	only("C", 1275, 50)
	only("A", -5, 50)

	// C unplugged mid-pulse: its ring is gone, A keeps drawing, and a pulse started now only
	// reaches the outputs that exist.
	m.SetOutputs(layout()[1:])
	if got := centres("C"); len(got) != 0 {
		t.Fatalf("ring for an unplugged output: %+v", got)
	}
	only("A", -5, 50)
	m.Pulse(pt(-5, 60), core.PulseClick, t0)
	if got := centres("A"); len(got) != 2 {
		t.Fatalf("A rings = %+v, want both pulses", got)
	}

	// Replugged and repositioned: both pulses re-clip onto C's new origin.
	moved := layout()
	moved[0] = out("C", -1280, 50, 1280, 1024, 2)
	m.SetOutputs(moved)
	if got := centres("C"); len(got) != 2 || got[0].X != 1275 || got[0].Y != 0 || got[1].Y != 10 {
		t.Fatalf("C rings after replug+move = %+v", got)
	}

	// An output appearing under an offscreen pulse picks it up without a new Pulse call.
	m.Pulse(pt(5000, 100), core.PulseType, t0)
	if got := centres("A"); len(got) != 2 {
		t.Fatalf("an offscreen pulse reached A: %+v", got)
	}
	m.SetOutputs(append(moved, out("D", 4900, 0, 300, 300, 1)))
	if got := centres("D"); len(got) != 1 || got[0].X != 100 || got[0].Y != 100 || got[0].Kind != core.PulseType {
		t.Fatalf("D rings = %+v", got)
	}

	// Finished pulses are dropped from the cache too: a later layout change cannot revive them.
	m.Tick(t0.Add(PulseDuration))
	m.SetOutputs(layout())
	for _, name := range []string{"A", "B", "C"} {
		if got := centres(name); len(got) != 0 {
			t.Fatalf("output %s revived finished pulses: %+v", name, got)
		}
	}
	if m.RingCap() != 0 {
		t.Errorf("RingCap = %d, want 0", m.RingCap())
	}
}

func TestResetEmptiesCachedRings(t *testing.T) {
	m := newModel()
	m.Pulse(pt(-5, 50), core.PulseClick, t0)
	m.Reset()
	for _, name := range []string{"A", "C"} {
		if got := ringsAt(m, name, t0); len(got) != 0 {
			t.Errorf("output %s still has rings after Reset: %+v", name, got)
		}
	}
}
