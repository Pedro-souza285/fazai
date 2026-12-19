package dots_test

import (
	"math"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/hud/dots"
)

func run(f *dots.Field, d, frame time.Duration) {
	for t := time.Duration(0); t < d; t += frame {
		f.Advance(frame)
	}
}

// rowSpread is how far lit power sits from the middle row, a measure of the braid's width.
func rowSpread(f *dots.Field) float64 {
	mid := float64(dots.Rows-1) / 2
	sum, weight := 0.0, 0.0
	for i, d := range f.Dots() {
		row := float64(i / dots.Columns)
		sum += d.Power * math.Abs(row-mid)
		weight += d.Power
	}
	return sum / max(weight, 1e-9)
}

func lit(f *dots.Field) float64 {
	total := 0.0
	for _, d := range f.Dots() {
		total += d.Power
	}
	return total
}

func TestDotsAreBoundedAndFinite(t *testing.T) {
	f := dots.New()
	if len(f.Dots()) != dots.Count {
		t.Fatalf("dots = %d, want %d", len(f.Dots()), dots.Count)
	}
	f.SetMode(dots.Voice)
	for i := range 600 {
		f.SetLevel(float64(i%7) / 3) // includes values above 1
		f.Advance(time.Duration(1+i%40) * time.Millisecond)
		for n, d := range f.Dots() {
			if d.Power < 0 || d.Power > 1 || d.Fresh < 0 || d.Fresh > 1 || math.IsNaN(d.Power+d.Fresh) {
				t.Fatalf("step %d dot %d = %+v", i, n, d)
			}
		}
	}
	f.SetLevel(math.NaN())
	f.Advance(time.Hour) // a long stall is capped
	for n, d := range f.Dots() {
		if math.IsNaN(d.Power) || d.Power < 0 || d.Power > 1 {
			t.Fatalf("after NaN and stall dot %d = %+v", n, d)
		}
	}
}

func TestVoiceWidensTheBraid(t *testing.T) {
	quiet := dots.New()
	quiet.SetMode(dots.Voice)
	run(quiet, 1500*time.Millisecond, time.Second/60)

	loud := dots.New()
	loud.SetMode(dots.Voice)
	for range 90 {
		loud.SetLevel(0.9)
		loud.Advance(time.Second / 60)
	}
	if !(rowSpread(loud) > rowSpread(quiet)+0.2) {
		t.Fatalf("loud spread %.3f not wider than quiet %.3f", rowSpread(loud), rowSpread(quiet))
	}
}

func TestFreshPeaksThenATrail(t *testing.T) {
	f := dots.New()
	f.SetMode(dots.Voice)
	for range 30 {
		f.SetLevel(1)
		f.Advance(time.Second / 60)
	}
	fresh := 0.0
	for _, d := range f.Dots() {
		fresh = max(fresh, d.Fresh*d.Power)
	}
	if fresh < 0.5 {
		t.Fatalf("speaking field has no fresh peak: %.3f", fresh)
	}
	before := lit(f)
	f.SetMode(dots.Rest)
	f.Advance(time.Second / 60)
	after := lit(f)
	if after <= 0 || after >= before*1.5 {
		t.Fatalf("lit %.3f → %.3f, want a decaying trail, not a cut", before, after)
	}
}

func TestWorkGlintTravels(t *testing.T) {
	f := dots.New()
	f.SetMode(dots.Work)
	run(f, 500*time.Millisecond, time.Second/60)
	brightest := func() int {
		best, col := -1.0, 0
		for c := range dots.Columns {
			p := f.Dots()[(dots.Rows/2)*dots.Columns+c].Power
			if p > best {
				best, col = p, c
			}
		}
		return col
	}
	a := brightest()
	run(f, 300*time.Millisecond, time.Second/60)
	if b := brightest(); a == b {
		t.Fatalf("glint stayed at column %d", a)
	}
	if f.Settled() {
		t.Fatal("a working field must keep ticking")
	}
}

func TestStillModesSettleAndStopTicking(t *testing.T) {
	for _, m := range []dots.Mode{dots.Rest, dots.Settle} {
		f := dots.New()
		f.SetMode(dots.Voice)
		f.SetLevel(1)
		run(f, 500*time.Millisecond, time.Second/60)
		f.SetMode(m)
		if f.Settled() {
			t.Fatalf("mode %d settled at once", m)
		}
		run(f, 3*time.Second, time.Second/60)
		if !f.Settled() {
			t.Fatalf("mode %d did not settle", m)
		}
	}
	v := dots.New()
	v.SetMode(dots.Voice)
	run(v, 3*time.Second, time.Second/60)
	if v.Settled() {
		t.Fatal("a listening field must keep ticking")
	}
}

func TestReducedWorkIsStill(t *testing.T) {
	f := dots.New()
	f.SetReduced(true)
	f.SetMode(dots.Work)
	run(f, 2*time.Second, time.Second/60)
	if !f.Settled() {
		t.Fatal("reduced working field kept moving")
	}
}

func TestFrameRateBarelyChangesThePicture(t *testing.T) {
	render := func(frame time.Duration) []dots.Dot {
		f := dots.New()
		f.SetMode(dots.Voice)
		f.SetLevel(0.6)
		run(f, time.Second, frame)
		return append([]dots.Dot(nil), f.Dots()...)
	}
	a, b := render(time.Second/60), render(time.Second/144)
	worst := 0.0
	for i := range a {
		worst = max(worst, math.Abs(a[i].Power-b[i].Power))
	}
	if worst > 0.25 {
		t.Fatalf("60 vs 144 fps differ by %.3f", worst)
	}
}

func TestCenterIsInsideTheDrawnExtent(t *testing.T) {
	for c := range dots.Columns {
		for r := range dots.Rows {
			x, y := dots.Center(c, r)
			if x <= 0 || x >= dots.Width || y <= 0 || y >= dots.Height {
				t.Fatalf("center(%d,%d) = %v,%v outside %v×%v", c, r, x, y, dots.Width, dots.Height)
			}
		}
	}
}
