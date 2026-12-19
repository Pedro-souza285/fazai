package scene

import (
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func out(name string, x, y, w, h, scale float64) desktop.Output {
	return desktop.Output{Name: name, Logical: desktop.Rect{X: x, Y: y, W: w, H: h}, Scale: scale}
}

// layout is three outputs with a negative origin, mixed scales, a vertical offset and a gap:
//
//	C: x -1280..0,   y 0..1024    scale 2
//	A: x 0..1920,    y 0..1080    scale 1
//	B: x 1920..3200, y 200..920   scale 1.5
//
// C and A share a seam at x=0; the strip x<0, y 1024..1080 belongs to no output.
func layout() []desktop.Output {
	return []desktop.Output{
		out("C", -1280, 0, 1280, 1024, 2),
		out("A", 0, 0, 1920, 1080, 1),
		out("B", 1920, 200, 1280, 720, 1.5),
	}
}

func newModel() *Model {
	m := New()
	m.SetOutputs(layout())
	return m
}

func list(t *testing.T, m *Model, output string) *DrawList {
	t.Helper()
	dl := m.List(output)
	if dl == nil {
		t.Fatalf("no draw list for output %q", output)
	}
	return dl
}

func mustAdd(t *testing.T, m *Model, id string, a core.Annotation) {
	t.Helper()
	if !m.Add(id, a, t0) {
		t.Fatalf("Add(%q, %+v) = false, want true", id, a)
	}
}

// wantIDs checks the ids of dl's items, in order.
func wantIDs(t *testing.T, dl *DrawList, want ...string) {
	t.Helper()
	var got []string
	for _, it := range dl.Items {
		got = append(got, it.ID)
	}
	if len(got) != len(want) {
		t.Fatalf("output %s items = %v, want %v", dl.Output, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("output %s items = %v, want %v", dl.Output, got, want)
		}
	}
}

func rect(x, y, w, h float64) core.Annotation {
	return core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: x, Y: y, W: w, H: h}}
}

func TestIDsAreUniqueAcrossGoroutines(t *testing.T) {
	var ids IDs
	const workers, each = 8, 100
	got := make(chan string, workers*each)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range each {
				got <- ids.Next()
			}
		}()
	}
	wg.Wait()
	close(got)
	seen := map[string]bool{}
	for id := range got {
		if id == "" || seen[id] {
			t.Fatalf("id %q is empty or repeated", id)
		}
		seen[id] = true
	}
	if len(seen) != workers*each {
		t.Fatalf("got %d ids, want %d", len(seen), workers*each)
	}
}

func TestAddRejectsInvalid(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	r := desktop.Rect{X: 10, Y: 10, W: 50, H: 40}
	cases := []struct {
		name string
		id   string
		a    core.Annotation
	}{
		{"empty id", "", core.Annotation{Kind: core.AnnRect, Rect: r}},
		{"negative ttl", "x", core.Annotation{Kind: core.AnnRect, Rect: r, TTL: -time.Second}},
		{"unknown kind", "x", core.Annotation{Kind: "star", Rect: r}},
		{"empty kind", "x", core.Annotation{Rect: r}},
		{"circle zero width", "x", core.Annotation{Kind: core.AnnCircle, Rect: desktop.Rect{X: 1, Y: 1, W: 0, H: 5}}},
		{"rect negative height", "x", core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 1, Y: 1, W: 5, H: -5}}},
		{"highlight empty", "x", core.Annotation{Kind: core.AnnHighlight}},
		{"rect nan", "x", core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: nan, Y: 1, W: 5, H: 5}}},
		{"rect inf width", "x", core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 1, Y: 1, W: inf, H: 5}}},
		{"rect extent overflows", "x", core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: math.MaxFloat64, Y: 1, W: math.MaxFloat64, H: 5}}},
		{"arrow zero length", "x", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 5, Y: 5}, To: desktop.Point{X: 5, Y: 5}}},
		{"arrow nan tip", "x", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 5, Y: 5}, To: desktop.Point{X: nan, Y: 5}}},
		{"label blank text", "x", core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 5, Y: 5}, Text: " \t"}},
		{"label infinite anchor", "x", core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: inf, Y: 5}, Text: "hi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel()
			v := m.Version()
			if m.Add(tc.id, tc.a, t0) {
				t.Fatal("Add accepted an invalid annotation")
			}
			if m.Version() != v {
				t.Error("a rejected Add rebuilt the draw lists")
			}
			if next, changed := m.Tick(t0.Add(time.Hour)); !next.IsZero() || changed {
				t.Errorf("rejected annotation left state behind: next=%v changed=%v", next, changed)
			}
		})
	}
}

func TestAddAcceptsEveryKindAndEdgeValid(t *testing.T) {
	m := newModel()
	r := desktop.Rect{X: 100, Y: 100, W: 80, H: 40}
	mustAdd(t, m, "circle", core.Annotation{Kind: core.AnnCircle, Rect: r})
	mustAdd(t, m, "rect", core.Annotation{Kind: core.AnnRect, Rect: r})
	mustAdd(t, m, "arrow", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 10, Y: 10}, To: desktop.Point{X: 90, Y: 60}})
	mustAdd(t, m, "label", core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 300, Y: 300}, Text: "Click here"})
	mustAdd(t, m, "highlight", core.Annotation{Kind: core.AnnHighlight, Rect: r})
	// A short but nonzero arrow is still an arrow: barbs scale down instead of rejecting it.
	mustAdd(t, m, "tiny", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 500, Y: 500}, To: desktop.Point{X: 500.5, Y: 500}})

	a := list(t, m, "A")
	wantIDs(t, a, "circle", "rect", "arrow", "label", "tiny")
	if !a.Dim || len(a.Holes) != 1 {
		t.Fatalf("highlight: Dim=%v holes=%v, want dimmed with one hole", a.Dim, a.Holes)
	}
	kinds := []core.AnnotationKind{core.AnnCircle, core.AnnRect, core.AnnArrow, core.AnnLabel, core.AnnArrow}
	for i, it := range a.Items {
		if it.Kind != kinds[i] {
			t.Errorf("item %d kind = %s, want %s", i, it.Kind, kinds[i])
		}
	}
	tiny := a.Items[4]
	if d := math.Hypot(tiny.HeadL.X-tiny.To.X, tiny.HeadL.Y-tiny.To.Y); math.Abs(d-0.2) > 1e-9 {
		t.Errorf("tiny arrow barb length = %v, want 0.2 (40%% of the shaft)", d)
	}
}

func TestColorMapping(t *testing.T) {
	cases := map[string]Color{"": ColorAccent, "accent": ColorAccent, "warn": ColorWarn, "ok": ColorOk, "magenta": ColorAccent}
	for in, want := range cases {
		m := newModel()
		a := rect(10, 10, 20, 20)
		a.Color = in
		mustAdd(t, m, "r", a)
		if got := list(t, m, "A").Items[0].Color; got != want {
			t.Errorf("colour %q mapped to %v, want %v", in, got, want)
		}
	}
}

func TestNegativeOriginAndMixedScales(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "r", rect(-1000, 100, 200, 100)) // inside C, whose origin is (-1280, 0)
	c := list(t, m, "C")
	wantIDs(t, c, "r")
	if got, want := c.Items[0].Rect, (desktop.Rect{X: 280, Y: 100, W: 200, H: 100}); got != want {
		t.Errorf("C rect = %+v, want %+v", got, want)
	}
	wantIDs(t, list(t, m, "A"))
	wantIDs(t, list(t, m, "B"))

	mustAdd(t, m, "b", rect(2000, 300, 10, 10)) // inside B, origin (1920, 200)
	if got, want := list(t, m, "B").Items[0].Rect, (desktop.Rect{X: 80, Y: 100, W: 10, H: 10}); got != want {
		t.Errorf("B rect = %+v, want %+v", got, want)
	}

	// Scale is carried for snapping but never enters the geometry: the same scene on an all-1x
	// layout yields identical items.
	flat := layout()
	for i := range flat {
		flat[i].Scale = 1
	}
	m2 := New()
	m2.SetOutputs(flat)
	mustAdd(t, m2, "r", rect(-1000, 100, 200, 100))
	mustAdd(t, m2, "b", rect(2000, 300, 10, 10))
	for _, name := range []string{"A", "B", "C"} {
		if !reflect.DeepEqual(list(t, m, name).Items, list(t, m2, name).Items) {
			t.Errorf("output %s: items depend on scale", name)
		}
	}
	for name, want := range map[string]float64{"C": 2, "A": 1, "B": 1.5} {
		if got := list(t, m, name).Scale; got != want {
			t.Errorf("output %s Scale = %v, want %v", name, got, want)
		}
	}
}

func TestShapeBoundariesUsePaddedBounds(t *testing.T) {
	cases := []struct {
		name string
		x, w float64 // rect on y=100..120, left of A
		inA  bool
	}{
		{"touches seam", -100, 100, true},
		{"reaches 1px into the stroke pad", -107, 100, true},
		{"ends exactly at the pad edge", -108, 100, false},
		{"far left, entirely inside C", -500, 100, false},
		{"starts exactly on the seam", 0, 50, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel()
			mustAdd(t, m, "r", rect(tc.x, 100, tc.w, 20))
			got := len(list(t, m, "A").Items) == 1
			if got != tc.inA {
				t.Errorf("on A = %v, want %v", got, tc.inA)
			}
		})
	}
	// The same rule on the other side of A: B's padded left edge is 1912.
	m := newModel()
	mustAdd(t, m, "r", rect(1800, 300, 112, 20)) // right edge 1912 touches B's pad
	wantIDs(t, list(t, m, "B"))
	m = newModel()
	mustAdd(t, m, "r", rect(1800, 300, 113, 20)) // right edge 1913 overlaps it
	wantIDs(t, list(t, m, "B"), "r")
}

func TestSpanningShapeKeepsFullGeometryOnEachOutput(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "r", rect(-100, 100, 200, 100)) // straddles the C|A seam
	c, a := list(t, m, "C"), list(t, m, "A")
	wantIDs(t, c, "r")
	wantIDs(t, a, "r")
	if got, want := c.Items[0].Rect, (desktop.Rect{X: 1180, Y: 100, W: 200, H: 100}); got != want {
		t.Errorf("C rect = %+v, want unclamped %+v (extends past C's 1280 width)", got, want)
	}
	if got, want := a.Items[0].Rect, (desktop.Rect{X: -100, Y: 100, W: 200, H: 100}); got != want {
		t.Errorf("A rect = %+v, want unclamped %+v (starts left of A)", got, want)
	}
	wantIDs(t, list(t, m, "B"))
}

func TestShapeInGapIsOnNoOutputUntilHotplug(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "gap", rect(-500, 1040, 100, 30)) // x<0 and y 1040..1070: below C, left of A
	for _, name := range []string{"A", "B", "C"} {
		wantIDs(t, list(t, m, name))
	}
	// An output appears under it: the stored annotation lands there.
	m.SetOutputs(append(layout(), out("D", -1280, 1024, 1280, 300, 1)))
	wantIDs(t, list(t, m, "D"), "gap")
	if got, want := list(t, m, "D").Items[0].Rect, (desktop.Rect{X: 780, Y: 16, W: 100, H: 30}); got != want {
		t.Errorf("D rect = %+v, want %+v", got, want)
	}
}

func TestArrowClipsBySegmentNotBoundingBox(t *testing.T) {
	m := New()
	m.SetOutputs([]desktop.Output{out("X", 0, 0, 100, 100, 1)})
	// The bounding box (-60..40) overlaps X but the line x+y=-20 never gets within the 8 px pad.
	mustAdd(t, m, "miss", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: -60, Y: 40}, To: desktop.Point{X: 40, Y: -60}})
	wantIDs(t, list(t, m, "X"))
	// Same tail, flatter line: it enters X at (0, 4), well inside the pad.
	mustAdd(t, m, "hit", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: -60, Y: 40}, To: desktop.Point{X: 40, Y: -20}})
	wantIDs(t, list(t, m, "X"), "hit")
}

func TestArrowSpanningSeam(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "a", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: -100, Y: 50}, To: desktop.Point{X: 100, Y: 50}})
	c, a := list(t, m, "C"), list(t, m, "A")
	wantIDs(t, c, "a")
	wantIDs(t, a, "a")
	if got := c.Items[0].From; got != (desktop.Point{X: 1180, Y: 50}) {
		t.Errorf("C From = %+v", got)
	}
	if got := a.Items[0].To; got != (desktop.Point{X: 100, Y: 50}) {
		t.Errorf("A To = %+v", got)
	}
	// Barbs are translated with the shaft, not left in desktop space.
	if d := math.Hypot(a.Items[0].HeadL.X-a.Items[0].To.X, a.Items[0].HeadL.Y-a.Items[0].To.Y); math.Abs(d-ArrowHeadLen) > 1e-9 {
		t.Errorf("A barb length = %v, want %v", d, ArrowHeadLen)
	}
	wantIDs(t, list(t, m, "B"))
}

func TestArrowBarbsCountForClipping(t *testing.T) {
	// A horizontal arrow 10 px above X: its shaft is outside the 8 px pad, but the barbs
	// (±12·sin 28° ≈ 5.6 px off the shaft) reach into it.
	m := New()
	m.SetOutputs([]desktop.Output{out("X", 0, 0, 200, 100, 1)})
	mustAdd(t, m, "near", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 10, Y: -10}, To: desktop.Point{X: 80, Y: -10}})
	wantIDs(t, list(t, m, "X"), "near")
	// 20 px above even the barbs stay out of it.
	mustAdd(t, m, "far", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 10, Y: -20}, To: desktop.Point{X: 80, Y: -20}})
	wantIDs(t, list(t, m, "X"), "near")
}

func TestArrowHeadGeometry(t *testing.T) {
	for _, tc := range []struct {
		name string
		to   float64
		want float64
	}{
		{"long", 110, ArrowHeadLen},
		{"shaft shorter than 30 px scales the barbs to 40%", 20, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel()
			mustAdd(t, m, "a", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 10, Y: 10}, To: desktop.Point{X: tc.to, Y: 10}})
			it := list(t, m, "A").Items[0]
			for _, h := range []desktop.Point{it.HeadL, it.HeadR} {
				if d := math.Hypot(h.X-it.To.X, h.Y-it.To.Y); math.Abs(d-tc.want) > 1e-9 {
					t.Errorf("barb length = %v, want %v", d, tc.want)
				}
				if h.X >= it.To.X {
					t.Errorf("barb %+v does not trail the tip %+v", h, it.To)
				}
				if ang := math.Atan2(math.Abs(h.Y-it.To.Y), it.To.X-h.X); math.Abs(ang-ArrowHeadAngle) > 1e-9 {
					t.Errorf("barb angle = %v, want %v", ang, ArrowHeadAngle)
				}
			}
			if (it.HeadL.Y-it.To.Y)*(it.HeadR.Y-it.To.Y) >= 0 {
				t.Errorf("barbs %+v and %+v are on the same side of the shaft", it.HeadL, it.HeadR)
			}
		})
	}
}

func TestLabelBelongsToTheOutputHoldingItsAnchor(t *testing.T) {
	cases := []struct {
		name string
		from desktop.Point
		on   string // "" = no output
		at   desktop.Point
	}{
		{"seam point is A's (left edge inclusive)", desktop.Point{X: 0, Y: 50}, "A", desktop.Point{X: 0, Y: 50}},
		{"just left of the seam is C's", desktop.Point{X: -0.5, Y: 50}, "C", desktop.Point{X: 1279.5, Y: 50}},
		{"inside B", desktop.Point{X: 2000, Y: 300}, "B", desktop.Point{X: 80, Y: 100}},
		{"gap", desktop.Point{X: -10, Y: 1050}, "", desktop.Point{}},
		{"right edge is exclusive: A|B seam row above B", desktop.Point{X: 1920, Y: 50}, "", desktop.Point{}},
		{"offscreen", desktop.Point{X: 9999, Y: 9999}, "", desktop.Point{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel()
			mustAdd(t, m, "l", core.Annotation{Kind: core.AnnLabel, From: tc.from, Text: "hi"})
			for _, name := range []string{"A", "B", "C"} {
				dl := list(t, m, name)
				if name != tc.on {
					wantIDs(t, dl)
					continue
				}
				wantIDs(t, dl, "l")
				if dl.Items[0].From != tc.at || dl.Items[0].Text != "hi" {
					t.Errorf("label = %+v, want From %+v", dl.Items[0], tc.at)
				}
			}
		})
	}
}

func TestMultipleHighlightsDimEveryOutputWithOneHoleEach(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "h1", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 100, Y: 100, W: 50, H: 50}})
	mustAdd(t, m, "h2", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 2000, Y: 300, W: 60, H: 40}})
	mustAdd(t, m, "h3", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: -50, Y: 500, W: 100, H: 20}}) // spans C|A
	for _, name := range []string{"A", "B", "C"} {
		if !list(t, m, name).Dim {
			t.Errorf("output %s is not dimmed", name)
		}
		wantIDs(t, list(t, m, name)) // holes are not items
	}
	if got, want := list(t, m, "A").Holes, []desktop.Rect{{X: 100, Y: 100, W: 50, H: 50}, {X: -50, Y: 500, W: 100, H: 20}}; !reflect.DeepEqual(got, want) {
		t.Errorf("A holes = %+v, want %+v", got, want)
	}
	if got, want := list(t, m, "B").Holes, []desktop.Rect{{X: 80, Y: 100, W: 60, H: 40}}; !reflect.DeepEqual(got, want) {
		t.Errorf("B holes = %+v, want %+v", got, want)
	}
	if got, want := list(t, m, "C").Holes, []desktop.Rect{{X: 1230, Y: 500, W: 100, H: 20}}; !reflect.DeepEqual(got, want) {
		t.Errorf("C holes = %+v, want unclamped %+v", got, want)
	}

	// Holes take no stroke pad: a rect that only touches the seam is not a hole on the far side.
	m = newModel()
	mustAdd(t, m, "edge", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: -100, Y: 10, W: 100, H: 10}})
	if n := len(list(t, m, "A").Holes); n != 0 {
		t.Errorf("A has %d holes for a rect ending on the seam, want 0", n)
	}
	if !list(t, m, "A").Dim {
		t.Error("A must still be dimmed: highlight dims everything but its rect")
	}

	// Clearing one highlight keeps the others; clearing the last undims.
	m = newModel()
	mustAdd(t, m, "h1", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 100, Y: 100, W: 50, H: 50}})
	mustAdd(t, m, "h2", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 300, Y: 300, W: 50, H: 50}})
	m.Clear("h1")
	if a := list(t, m, "A"); !a.Dim || len(a.Holes) != 1 || a.Holes[0].X != 300 {
		t.Errorf("after clearing h1: %+v", a)
	}
	m.Clear("h2")
	if a := list(t, m, "A"); a.Dim || len(a.Holes) != 0 {
		t.Errorf("after clearing both: %+v", a)
	}
}

func TestReplaceKeepsOrderAndPosition(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "one", rect(10, 10, 10, 10))
	mustAdd(t, m, "two", rect(30, 10, 10, 10))
	mustAdd(t, m, "one", core.Annotation{Kind: core.AnnCircle, Rect: desktop.Rect{X: 50, Y: 10, W: 10, H: 10}})
	a := list(t, m, "A")
	wantIDs(t, a, "one", "two")
	if a.Items[0].Kind != core.AnnCircle || a.Items[0].Rect.X != 50 {
		t.Errorf("replaced item = %+v", a.Items[0])
	}
}

func TestNoSilentEviction(t *testing.T) {
	m := newModel()
	var ids IDs
	const n = 500
	for range n {
		mustAdd(t, m, ids.Next(), rect(10, 10, 5, 5))
	}
	if got := len(list(t, m, "A").Items); got != n {
		t.Fatalf("kept %d of %d annotations", got, n)
	}
}

func TestClearAndReset(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "a", rect(10, 10, 10, 10))
	mustAdd(t, m, "b", rect(30, 10, 10, 10))
	m.Pulse(desktop.Point{X: 100, Y: 100}, core.PulseClick, t0)

	v := m.Version()
	m.Clear("nope")
	if m.Version() != v {
		t.Error("clearing an unknown id rebuilt the lists")
	}
	m.Clear("a")
	wantIDs(t, list(t, m, "A"), "b")

	m.Clear("")
	wantIDs(t, list(t, m, "A"))
	if m.RingCap() != 1 {
		t.Error(`Clear("") must leave pulses alone`)
	}
	v = m.Version()
	m.Clear("")
	if m.Version() != v {
		t.Error("clearing an empty scene rebuilt the lists")
	}

	mustAdd(t, m, "c", rect(10, 10, 10, 10))
	m.Reset()
	wantIDs(t, list(t, m, "A"))
	if m.RingCap() != 0 {
		t.Error("Reset left pulses behind")
	}
	// Cancelled annotations must not leave an expiry behind.
	mustAdd(t, m, "d", core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 1, Y: 1, W: 5, H: 5}, TTL: time.Second})
	m.Clear("d")
	if next, changed := m.Tick(t0.Add(time.Minute)); !next.IsZero() || changed {
		t.Errorf("cleared TTL annotation still scheduled: next=%v changed=%v", next, changed)
	}
}

func TestExpiry(t *testing.T) {
	m := newModel()
	ttl := func(id string, d time.Duration) {
		a := rect(10, 10, 5, 5)
		a.TTL = d
		mustAdd(t, m, id, a)
	}
	ttl("short", 2*time.Second)
	ttl("long", 5*time.Second)
	ttl("forever", 0)
	before := list(t, m, "A")

	next, changed := m.Tick(t0.Add(2*time.Second - time.Nanosecond))
	if changed || !next.Equal(t0.Add(2*time.Second)) {
		t.Fatalf("just before expiry: next=%v changed=%v", next, changed)
	}
	if m.List("A") != before {
		t.Error("an idle tick rebuilt the list")
	}

	next, changed = m.Tick(t0.Add(2 * time.Second)) // expires exactly at start+TTL
	if !changed || !next.Equal(t0.Add(5*time.Second)) {
		t.Fatalf("at expiry: next=%v changed=%v", next, changed)
	}
	wantIDs(t, list(t, m, "A"), "long", "forever")
	wantIDs(t, before, "short", "long", "forever") // the old list is immutable

	next, changed = m.Tick(t0.Add(time.Hour))
	if !changed || !next.IsZero() {
		t.Fatalf("after all TTLs: next=%v changed=%v", next, changed)
	}
	wantIDs(t, list(t, m, "A"), "forever")
	if next, changed = m.Tick(t0.Add(24 * time.Hour)); changed || !next.IsZero() {
		t.Fatalf("zero TTL expired: next=%v changed=%v", next, changed)
	}
}

func TestReplacingResetsTheTTL(t *testing.T) {
	m := newModel()
	a := rect(10, 10, 5, 5)
	a.TTL = time.Second
	mustAdd(t, m, "r", a)
	a.TTL = 0
	mustAdd(t, m, "r", a)
	if next, changed := m.Tick(t0.Add(time.Hour)); changed || !next.IsZero() {
		t.Fatalf("replacement kept the old TTL: next=%v changed=%v", next, changed)
	}
}

func TestHotplug(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "r", rect(-100, 100, 200, 100)) // straddles C|A
	mustAdd(t, m, "l", core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: -50, Y: 50}, Text: "x"})
	wantIDs(t, list(t, m, "C"), "r", "l")

	// Unplug C: its list disappears, A still shows the half it covers, and the label has no home.
	v := m.Version()
	m.SetOutputs(layout()[1:])
	if m.Version() == v {
		t.Error("SetOutputs did not rebuild")
	}
	if m.List("C") != nil {
		t.Error("list for an unplugged output")
	}
	wantIDs(t, list(t, m, "A"), "r")

	// Replug: the annotations were kept in desktop space and land back where they were.
	m.SetOutputs(layout())
	wantIDs(t, list(t, m, "C"), "r", "l")
	if got := list(t, m, "C").Items[0].Rect.X; got != 1180 {
		t.Errorf("C rect X = %v after replug, want 1180", got)
	}

	// Reposition C one row down: local coordinates follow the new origin.
	moved := layout()
	moved[0] = out("C", -1280, 50, 1280, 1024, 2)
	m.SetOutputs(moved)
	if got := list(t, m, "C").Items[0].Rect; got.Y != 50 || got.X != 1180 {
		t.Errorf("C rect = %+v after move, want X 1180 Y 50", got)
	}
	if got := list(t, m, "C").Items[1].From; got.Y != 0 {
		t.Errorf("label From = %+v after move, want Y 0", got)
	}

	// Garbage outputs are ignored; the compositor's scale is carried as given.
	m.SetOutputs([]desktop.Output{
		out("", 0, 0, 100, 100, 1),
		out("flat", 0, 0, 0, 100, 1),
		out("nan", math.NaN(), 0, 100, 100, 1),
		out("frac", 0, 0, 100, 100, 1.25),
	})
	if m.List("") != nil || m.List("flat") != nil || m.List("nan") != nil {
		t.Error("an invalid output got a list")
	}
	if got := list(t, m, "frac").Scale; got != 1.25 {
		t.Errorf("Scale = %v, want 1.25", got)
	}

	// No outputs at all is fine.
	m.SetOutputs(nil)
	if m.List("A") != nil {
		t.Error("list with no outputs")
	}
	mustAdd(t, m, "late", rect(1, 1, 5, 5))
}

func TestListsAreImmutableSnapshots(t *testing.T) {
	m := newModel()
	mustAdd(t, m, "a", rect(10, 10, 5, 5))
	old := list(t, m, "A")
	mustAdd(t, m, "b", rect(30, 10, 5, 5))
	if list(t, m, "A") == old {
		t.Error("Add reused the old list")
	}
	wantIDs(t, old, "a")
	wantIDs(t, list(t, m, "A"), "a", "b")
}

func TestClipHelpers(t *testing.T) {
	r := desktop.Rect{X: 0, Y: 0, W: 10, H: 10}
	if overlaps(r, desktop.Rect{X: 10, Y: 0, W: 5, H: 5}) {
		t.Error("rects that only touch overlap")
	}
	if !overlaps(r, desktop.Rect{X: 9.99, Y: 0, W: 5, H: 5}) {
		t.Error("rects sharing area do not overlap")
	}
	segs := []struct {
		name string
		a, b desktop.Point
		want bool
	}{
		{"inside", desktop.Point{X: 2, Y: 2}, desktop.Point{X: 3, Y: 3}, true},
		{"crossing", desktop.Point{X: -5, Y: 5}, desktop.Point{X: 15, Y: 5}, true},
		{"vertical crossing", desktop.Point{X: 5, Y: -5}, desktop.Point{X: 5, Y: 15}, true},
		{"parallel outside", desktop.Point{X: -5, Y: 11}, desktop.Point{X: 15, Y: 11}, false},
		{"vertical outside", desktop.Point{X: 11, Y: -5}, desktop.Point{X: 11, Y: 15}, false},
		{"ends on edge", desktop.Point{X: -5, Y: 5}, desktop.Point{X: 0, Y: 5}, true},
		{"stops short", desktop.Point{X: -5, Y: 5}, desktop.Point{X: -0.1, Y: 5}, false},
		{"passes the corner", desktop.Point{X: 12, Y: 9}, desktop.Point{X: 9, Y: 12}, false},
		{"cuts the corner", desktop.Point{X: 12, Y: 7}, desktop.Point{X: 7, Y: 12}, true},
		{"diagonal bbox overlap only", desktop.Point{X: -6, Y: 4}, desktop.Point{X: 4, Y: -6}, false},
	}
	for _, s := range segs {
		if got := segmentHits(r, s.a, s.b); got != s.want {
			t.Errorf("segmentHits %s = %v, want %v", s.name, got, s.want)
		}
	}
	if circleTouches(r, desktop.Point{X: 15, Y: 5}, 5) {
		t.Error("a disc tangent to the rect touches it")
	}
	if !circleTouches(r, desktop.Point{X: 15, Y: 5}, 5.01) {
		t.Error("a disc reaching into the rect does not touch it")
	}
	if circleTouches(r, desktop.Point{X: 13, Y: 13}, 4) { // corner distance √18 ≈ 4.24
		t.Error("a disc short of the corner touches it")
	}
	if !circleTouches(r, desktop.Point{X: 13, Y: 13}, 4.3) {
		t.Error("a disc past the corner does not touch it")
	}
	if circleTouches(r, desktop.Point{X: 5, Y: 5}, 0) {
		t.Error("a zero-radius disc touches")
	}
}

func TestReleasedEntriesAreZeroedInTheBackingArray(t *testing.T) {
	cases := []struct {
		name    string
		release func(m *Model)
		left    int
	}{
		{"clear one", func(m *Model) { m.Clear("l2") }, 2},
		{"clear all", func(m *Model) { m.Clear("") }, 0},
		{"reset", func(m *Model) { m.Reset() }, 0},
		{"ttl expiry", func(m *Model) { m.Tick(t0.Add(2 * time.Second)) }, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newModel()
			for _, id := range []string{"l1", "l2", "l3"} {
				a := core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 10, Y: 10}, Text: "text of " + id}
				if id == "l1" {
					a.TTL = time.Second
				}
				mustAdd(t, m, id, a)
			}
			tc.release(m)
			if len(m.entries) != tc.left {
				t.Fatalf("%d entries left, want %d", len(m.entries), tc.left)
			}
			dead := m.entries[len(m.entries):cap(m.entries)]
			if len(dead) == 0 {
				t.Fatal("nothing was released")
			}
			for i, e := range dead {
				if e.item.ID != "" || e.item.Text != "" {
					t.Errorf("released slot %d still holds %q / %q", i, e.item.ID, e.item.Text)
				}
			}
		})
	}
}
