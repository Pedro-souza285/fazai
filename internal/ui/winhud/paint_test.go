package winhud

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// cells is a deterministic textRaster: mono's advances, and each non-space rune drawn as a
// solid cell of full coverage inside its advance, vertically centred. It counts draws per
// string. Errors can be injected for measuring (reported through takeErr, as GDI's are) and
// for drawing.
type cells struct {
	mono
	sc         scale
	draws      int
	drawn      map[string]int
	measureErr error
	drawErr    error
	pending    error
}

func newCells(t testing.TB, dpi int) *cells {
	return &cells{sc: mustScale(t, dpi), drawn: map[string]int{}}
}

func (c *cells) Advance(s string, f Font) int {
	if c.measureErr != nil && c.pending == nil {
		c.pending = c.measureErr
	}
	return c.mono.Advance(s, f)
}

func (c *cells) scale() scale { return c.sc }

func (c *cells) takeErr() error {
	err := c.pending
	c.pending = nil
	return err
}

func (c *cells) draw(m mask, s string, f Font) error {
	c.draws++
	c.drawn[s]++
	if c.drawErr != nil {
		return c.drawErr
	}
	adv := (&mono{}).Advance("x", f) // one rune's advance, without counting it as a measure
	gh := max(1, c.sc.dev(f.Spec().Size)*3/4)
	y0 := (m.h - gh) / 2
	i := 0
	for _, r := range s {
		if r != ' ' {
			x0, x1 := c.sc.dev(i*adv)+1, c.sc.dev((i+1)*adv)-1
			for y := max(0, y0); y < min(m.h, y0+gh); y++ {
				for x := max(0, x0); x < min(m.w, x1); x++ {
					m.cov[y*m.w+x] = 0xff
				}
			}
		}
		i++
	}
	return nil
}

func newTestPainter(t testing.TB, dpi int) (*painter, *cells) {
	t.Helper()
	text := newCells(t, dpi)
	p, err := newPainter(text)
	if err != nil {
		t.Fatal(err)
	}
	return p, text
}

func prepareOK(t testing.TB, p *painter, v hudmodel.View, b Bounds) {
	t.Helper()
	if _, err := p.prepare(v, b); err != nil {
		t.Fatal(err)
	}
	if p.current() == nil {
		t.Fatal("prepare succeeded without a frame")
	}
}

// mustButton is the frame's button for a, failing the test when there is none.
func mustButton(t testing.TB, f *Frame, a Action) Button {
	t.Helper()
	if f == nil {
		t.Fatalf("no frame for %v", a)
	}
	b, ok := button(*f, a)
	if !ok {
		t.Fatalf("frame has no %v button: %v", a, actions(*f))
	}
	return b
}

func TestNewPainterRefusesNoText(t *testing.T) {
	if _, err := newPainter(nil); err == nil {
		t.Error("a painter without text accepted")
	}
}

// Every state, Yolo on and off, and the localized fixtures paint at 1×, the fractional scales
// and 2×, on an 800×600 console and a 1080p desktop.
func TestPaintEveryStateAtEveryScale(t *testing.T) {
	seen := map[string]bool{}
	for _, dpi := range testDPIs {
		for wname, work := range testWorkAreas {
			for name, v := range testViews() {
				p, _ := newTestPainter(t, dpi)
				prepareOK(t, p, v, p.sc.boundsIn(work))
				f := p.current()
				if f.Empty() {
					t.Fatalf("%s: visible view composed no capsule", name)
				}
				id := name + "@" + wname
				paint := paintFor(t, p)
				checkPainted(t, id, f, p.sc, paint(Target{}))
				if v.Yolo && !hasText(*f, yoloLabel) {
					t.Errorf("%s: Yolo marker missing", id)
				}
				checkContrast(t, id, f, measureFrame(f, p.sc, paint), seen)
			}
		}
	}
}

func TestHiddenViewPaintsNothing(t *testing.T) {
	p, _ := newTestPainter(t, 144)
	prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1280, H: 900})
	prepareOK(t, p, hudmodel.View{}, Bounds{W: 1280, H: 900})
	if !p.current().Empty() {
		t.Fatal("hidden view has a frame")
	}
	var dst canvas
	if err := dst.reset(10, 10); err != nil {
		t.Fatal(err)
	}
	if err := p.fit(&dst); err != nil {
		t.Fatal(err)
	}
	if w, h := p.size(); w != 0 || h != 0 || dst.w != 0 || dst.h != 0 || len(dst.pix) != 0 {
		t.Errorf("hidden: painter %d×%d, dst %d×%d", w, h, dst.w, dst.h)
	}
	if err := p.paint(&dst, Target{}); !errors.Is(err, errNoFrame) {
		t.Errorf("painting nothing: %v", err)
	}
}

// paint never sizes its destination: an unsized or wrongly sized one is refused, so painting
// cannot allocate, even the first time.
func TestPaintRefusesAnUnfittedDestination(t *testing.T) {
	p, _ := newTestPainter(t, 120)
	prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1536, H: 830})
	w, h := p.size()
	var empty canvas
	if err := p.paint(&empty, Target{}); !errors.Is(err, errDstSize) {
		t.Errorf("unsized destination: %v", err)
	}
	if empty.w != 0 || cap(empty.pix) != 0 {
		t.Errorf("paint sized the destination: %d×%d cap %d", empty.w, empty.h, cap(empty.pix))
	}
	for _, sz := range [][2]int{{w - 1, h}, {w, h + 1}, {1, 1}} {
		var c canvas
		if err := c.resize(sz[0], sz[1]); err != nil {
			t.Fatal(err)
		}
		if err := p.paint(&c, Target{}); !errors.Is(err, errDstSize) {
			t.Errorf("%d×%d destination for %d×%d: %v", sz[0], sz[1], w, h, err)
		}
	}
	var dst canvas
	if err := p.fit(&dst); err != nil {
		t.Fatal(err)
	}
	if a := testing.AllocsPerRun(1, func() {
		if err := p.paint(&dst, Target{}); err != nil {
			t.Fatal(err)
		}
	}); a != 0 {
		t.Errorf("first paint into a fitted destination allocates %v", a)
	}
}

// Every byte of the destination is the frame's: nothing an earlier frame left survives.
func TestPaintLeavesNoStalePixels(t *testing.T) {
	p, _ := newTestPainter(t, 144)
	prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1706, H: 924})
	want := paintFor(t, p)(Target{})
	var dst canvas
	if err := p.fit(&dst); err != nil {
		t.Fatal(err)
	}
	for i := range dst.pix {
		dst.pix[i] = 0xab
	}
	if err := p.paint(&dst, Target{}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(dst.pix, want.pix) {
		t.Error("stale pixels survived a paint")
	}
}

// Each line and each button label is rasterized once per frame: the hovered look reuses the
// label's mask.
func TestEveryLabelIsRasterizedOnce(t *testing.T) {
	for _, v := range []hudmodel.View{fullView(core.StateWaiting), fullView(core.StatePaused), fullView(core.StateActing)} {
		p, text := newTestPainter(t, 168)
		prepareOK(t, p, v, Bounds{W: 1600, H: 860})
		f := p.current()
		want := len(f.Buttons)
		for _, tx := range f.Texts {
			if tx.S != "" {
				want++
			}
		}
		if text.draws != want {
			t.Errorf("%v: %d draws for %d lines and labels", v.State, text.draws, want)
		}
		for _, b := range f.Buttons {
			n := 0
			for _, tx := range f.Texts {
				if tx.S == b.Label.S {
					n++
				}
			}
			if got := text.drawn[b.Label.S]; got != n+1 {
				t.Errorf("%v: label %q drawn %d times", v.State, b.Label.S, got)
			}
		}
		before := text.draws
		for _, b := range f.Buttons {
			paintFor(t, p)(b.Target)
		}
		if text.draws != before {
			t.Errorf("%v: hovering drew %d lines", v.State, text.draws-before)
		}
	}
}

// An unchanged view costs one comparison: no composing, measuring, drawing or allocating.
func TestUnchangedPrepareDoesNoWork(t *testing.T) {
	p, text := newTestPainter(t, 120)
	v := fullView(core.StateWaiting)
	b := Bounds{W: 1536, H: 830}
	changed, err := p.prepare(v, b)
	if err != nil || !changed {
		t.Fatalf("first prepare: changed %v, %v", changed, err)
	}
	calls, draws := text.calls, text.draws
	allocs := testing.AllocsPerRun(50, func() {
		v.Level += 0.1 // the voice level never changes the capsule
		v.Hovered = !v.Hovered
		if changed, err := p.prepare(v, b); changed || err != nil {
			t.Fatalf("unchanged prepare: changed %v, %v", changed, err)
		}
	})
	if allocs != 0 || text.calls != calls || text.draws != draws {
		t.Errorf("unchanged prepare: %v allocs, %d measures, %d draws", allocs, text.calls-calls, text.draws-draws)
	}
}

// paint only copies: no measuring, drawing or allocating, and it leaves the painter as it was.
func TestPaintIsPureAndAllocationFree(t *testing.T) {
	p, text := newTestPainter(t, 168)
	prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1600, H: 860})
	f := p.current()
	allow := mustButton(t, f, ActionAllow)
	var dst canvas
	if err := p.fit(&dst); err != nil {
		t.Fatal(err)
	}
	base := bytes.Clone(p.base.pix)
	calls, draws := text.calls, text.draws
	hover := []Target{{}, allow.Target}
	i := 0
	allocs := testing.AllocsPerRun(100, func() {
		if err := p.paint(&dst, hover[i%2]); err != nil {
			t.Fatal(err)
		}
		i++
	})
	if allocs != 0 || text.calls != calls || text.draws != draws {
		t.Errorf("paint: %v allocs, %d measures, %d draws", allocs, text.calls-calls, text.draws-draws)
	}
	if !bytes.Equal(base, p.base.pix) || p.current() != f {
		t.Error("paint changed the painter")
	}
}

// Hovering repaints only the hovered button: every changed pixel lies inside it.
func TestHoverChangesOnlyTheButton(t *testing.T) {
	for _, dpi := range testDPIs {
		p, _ := newTestPainter(t, dpi)
		prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1920, H: 1000})
		f := p.current()
		mustButton(t, f, ActionAllow)
		mustButton(t, f, ActionDeny)
		paint := paintFor(t, p)
		rest := paint(Target{})
		for _, b := range f.Buttons {
			hov := paint(b.Target)
			r := p.sc.rect(b.Box)
			changed := 0
			for y := range rest.h {
				for x := range rest.w {
					if pixelAt(rest, x, y) == pixelAt(hov, x, y) {
						continue
					}
					changed++
					if x < r.x0 || x >= r.x1 || y < r.y0 || y >= r.y1 {
						t.Fatalf("dpi %d hover %v changed (%d, %d) outside %v", dpi, b.Target.Action, x, y, r)
					}
				}
			}
			if changed == 0 {
				t.Errorf("dpi %d: hovering %v changed nothing", dpi, b.Target.Action)
			}
		}
	}
}

// A hover bound to a question that is no longer on screen highlights nothing.
func TestHoverOfAReplacedQuestionShowsNothing(t *testing.T) {
	p, _ := newTestPainter(t, 96)
	v := fullView(core.StateWaiting)
	prepareOK(t, p, v, Bounds{W: 1920, H: 1000})
	old := mustButton(t, p.current(), ActionAllow)
	if old.Target.ApprovalID != "a1" {
		t.Fatalf("Allow answers %q", old.Target.ApprovalID)
	}
	v.Approval.ID = "a2"
	if changed, err := p.prepare(v, Bounds{W: 1920, H: 1000}); err != nil || !changed {
		t.Fatalf("new question: changed %v, %v", changed, err)
	}
	cur := mustButton(t, p.current(), ActionAllow)
	paint := paintFor(t, p)
	rest, stale, live := paint(Target{}), paint(old.Target), paint(cur.Target)
	if !bytes.Equal(rest.pix, stale.pix) {
		t.Error("a hover on the replaced question's Allow highlighted the new one")
	}
	if bytes.Equal(rest.pix, live.pix) {
		t.Error("the live question's Allow does not highlight")
	}
}

// A measuring failure refuses the frame: nothing stays prepared, so the caller hides rather
// than show an older frame, and the next prepare composes afresh, even for the same view.
func TestMeasureFailureLeavesNoFrame(t *testing.T) {
	p, text := newTestPainter(t, 144)
	good := fullView(core.StateWaiting)
	b := Bounds{W: 1280, H: 900}
	prepareOK(t, p, good, b)

	next := fullView(core.StateWaiting)
	next.Approval.ID, next.Yolo = "a2", true
	text.measureErr = errors.New("font gone")
	changed, err := p.prepare(next, b)
	if err == nil || !changed {
		t.Fatalf("failing measure: changed %v, err %v", changed, err)
	}
	if p.current() != nil {
		t.Error("a frame survived the failure")
	}
	var dst canvas
	if err := p.fit(&dst); err != nil || dst.w != 0 {
		t.Errorf("fit after failure: %d×%d, %v", dst.w, dst.h, err)
	}
	if err := p.paint(&dst, Target{}); !errors.Is(err, errNoFrame) {
		t.Errorf("paint after failure: %v", err)
	}

	// Retrying the same view while the font still fails keeps failing.
	if _, err := p.prepare(next, b); err == nil {
		t.Error("retry with a failing font accepted")
	}
	text.measureErr = nil
	changed, err = p.prepare(next, b)
	if err != nil || !changed || p.current() == nil || !hasText(*p.current(), yoloLabel) {
		t.Fatalf("recovery: changed %v, %v", changed, err)
	}
	if allow := mustButton(t, p.current(), ActionAllow); allow.Target.ApprovalID != "a2" {
		t.Errorf("recovered frame answers %+v", allow.Target)
	}
}

func TestDrawFailureLeavesNoFrame(t *testing.T) {
	p, text := newTestPainter(t, 96)
	b := Bounds{W: 1920, H: 1000}
	prepareOK(t, p, fullView(core.StateDone), b)
	text.drawErr = errors.New("DIB lost")
	if _, err := p.prepare(fullView(core.StateWaiting), b); err == nil || !strings.Contains(err.Error(), "DIB lost") {
		t.Fatalf("failed drawing: %v", err)
	}
	if p.current() != nil || p.base.w != 0 || len(p.tiles) != 0 || len(p.texts) != 0 || len(p.labels) != 0 {
		t.Error("state survived a failed draw")
	}
	text.drawErr = nil
	if changed, err := p.prepare(fullView(core.StateWaiting), b); err != nil || !changed || p.current() == nil {
		t.Fatalf("recovery: changed %v, %v", changed, err)
	}
}

// Every surface is bounded: a frame larger than the bounds is an error, not a huge buffer.
func TestOversizedFrameIsRefused(t *testing.T) {
	p, _ := newTestPainter(t, 768)
	// maxSide logical pixels are 8× that many device pixels at 768 DPI.
	f := &Frame{W: maxSide, H: 40, Radius: 14}
	if err := p.allocate(f); err == nil {
		t.Error("an 8× frame past the bounds was given a surface")
	}
	f = &Frame{W: 100, H: 40, Texts: []Text{{S: "x", Box: layout.Rect{W: maxSide, H: 40}}}}
	if err := p.rasterize(f); err == nil {
		t.Error("a line past the bounds was rasterized")
	}
}

// render only draws: into destinations allocate sized, without allocating, and without
// changing the frame, its hit targets, the masks or anything else of the painter.
func TestRenderIsPure(t *testing.T) {
	p, text := newTestPainter(t, 144)
	prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1706, H: 924})
	f := p.current()
	allow := mustButton(t, f, ActionAllow)
	snapshot := *f
	snapshot.Texts = slices.Clone(f.Texts)
	snapshot.Buttons = slices.Clone(f.Buttons)
	snapshot.Fills = slices.Clone(f.Fills)
	arena, base := bytes.Clone(p.arena), bytes.Clone(p.base.pix)
	tiles := slices.Clone(p.tiles)
	cx, cy := allow.Box.X+allow.Box.W/2, allow.Box.Y+allow.Box.H/2
	draws := text.draws
	if a := testing.AllocsPerRun(10, func() {
		if err := p.render(f, &p.base, p.tiles); err != nil {
			t.Fatal(err)
		}
	}); a != 0 {
		t.Errorf("render allocates %v", a)
	}
	if text.draws != draws {
		t.Errorf("render rasterized %d lines", text.draws-draws)
	}
	if !reflect.DeepEqual(*f, snapshot) || p.current() != f {
		t.Error("render changed the frame")
	}
	if got, ok := f.Hit(cx, cy); !ok || got != allow.Target {
		t.Errorf("Allow's centre hits %+v %v after render", got, ok)
	}
	if !bytes.Equal(arena, p.arena) {
		t.Error("render changed the masks")
	}
	if !bytes.Equal(base, p.base.pix) {
		t.Error("render is not deterministic: the base differs")
	}
	if len(tiles) != len(p.tiles) {
		t.Fatalf("render changed the tiles: %d, then %d", len(tiles), len(p.tiles))
	}
	for i := range tiles {
		if tiles[i].target != p.tiles[i].target || tiles[i].at != p.tiles[i].at || &tiles[i].pix.pix[0] != &p.tiles[i].pix.pix[0] {
			t.Errorf("render changed tile %d", i)
		}
	}
}

// render never sizes anything: malformed destinations are errors and stay as they were.
func TestRenderRefusesMalformedDestinations(t *testing.T) {
	p, _ := newTestPainter(t, 120)
	prepareOK(t, p, fullView(core.StateWaiting), Bounds{W: 1536, H: 830})
	f := p.current()
	var empty canvas
	if err := p.render(f, &empty, p.tiles); !errors.Is(err, errDstSize) || empty.w != 0 || cap(empty.pix) != 0 {
		t.Errorf("unsized base: %v, now %d×%d", err, empty.w, empty.h)
	}
	var wrong canvas
	if err := wrong.resize(p.base.w-1, p.base.h); err != nil {
		t.Fatal(err)
	}
	if err := p.render(f, &wrong, p.tiles); !errors.Is(err, errDstSize) || wrong.w != p.base.w-1 {
		t.Errorf("wrong-sized base: %v", err)
	}
	var base canvas
	if err := base.resize(p.base.w, p.base.h); err != nil {
		t.Fatal(err)
	}
	if err := p.render(f, &base, nil); !errors.Is(err, errTiles) {
		t.Errorf("missing tiles: %v", err)
	}
	moved := slices.Clone(p.tiles)
	moved[0].at.x0++
	if err := p.render(f, &base, moved); !errors.Is(err, errTiles) {
		t.Errorf("misplaced tile: %v", err)
	}
	unsized := slices.Clone(p.tiles)
	unsized[0].pix = canvas{}
	if err := p.render(f, &base, unsized); err == nil || unsized[0].pix.w != 0 {
		t.Errorf("unsized tile: %v, now %d×%d", err, unsized[0].pix.w, unsized[0].pix.h)
	}
	if err := p.render(f, &base, append(slices.Clone(p.tiles), hoverTile{})); !errors.Is(err, errTiles) {
		t.Errorf("extra tile: %v", err)
	}
}

// Repeated preparation reuses the painter's buffers once they have grown.
func TestPrepareReusesBuffers(t *testing.T) {
	p, _ := newTestPainter(t, 192)
	b := Bounds{W: 1920, H: 1044}
	a, w := fullView(core.StateWaiting), fullView(core.StateWaiting)
	w.Approval.ID = "a2"
	prepareOK(t, p, a, b)
	prepareOK(t, p, w, b)
	base, arena := &p.base.pix[0], &p.arena[0]
	tiles := make([]*byte, len(p.tiles))
	for i := range p.tiles {
		tiles[i] = &p.tiles[i].pix.pix[0]
	}
	prepareOK(t, p, a, b)
	if &p.base.pix[0] != base || &p.arena[0] != arena {
		t.Error("an equal-sized frame reallocated the base or the mask arena")
	}
	if len(p.tiles) != len(tiles) {
		t.Fatalf("%d tiles, then %d", len(tiles), len(p.tiles))
	}
	for i := range p.tiles {
		if &p.tiles[i].pix.pix[0] != tiles[i] {
			t.Errorf("tile %d reallocated", i)
		}
	}
}

func benchView(i int) hudmodel.View {
	v := localizedViews()["pt-BR-approval"]
	if i%2 == 1 {
		v = localizedViews()["de-DE-approval"]
	}
	return v
}

// BenchmarkPrepareAndPaintCold is a frame change: compose, measure, rasterize, fit, paint.
func BenchmarkPrepareAndPaintCold(b *testing.B) {
	p, _ := newTestPainter(b, 144)
	vs := []hudmodel.View{benchView(0), benchView(1)}
	bounds := Bounds{W: 1706, H: 924}
	var dst canvas
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if changed, err := p.prepare(vs[i%2], bounds); err != nil || !changed {
			b.Fatalf("prepare: changed %v, %v", changed, err)
		}
		if err := p.fit(&dst); err != nil {
			b.Fatal(err)
		}
		if err := p.paint(&dst, Target{}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPaintRepeat is a hover change on a prepared frame.
func BenchmarkPaintRepeat(b *testing.B) {
	p, _ := newTestPainter(b, 144)
	prepareOK(b, p, benchView(0), Bounds{W: 1706, H: 924})
	allow := mustButton(b, p.current(), ActionAllow)
	hover := []Target{{}, allow.Target}
	var dst canvas
	if err := p.fit(&dst); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if err := p.paint(&dst, hover[i%2]); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkPrepareUnchanged is an update that changes nothing on screen (the voice level).
func BenchmarkPrepareUnchanged(b *testing.B) {
	p, _ := newTestPainter(b, 144)
	v := benchView(0)
	prepareOK(b, p, v, Bounds{W: 1706, H: 924})
	b.ReportAllocs()
	for b.Loop() {
		v.Level += 0.01
		if changed, err := p.prepare(v, Bounds{W: 1706, H: 924}); err != nil || changed {
			b.Fatalf("unchanged prepare: changed %v, %v", changed, err)
		}
	}
}
