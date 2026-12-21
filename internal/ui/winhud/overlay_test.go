package winhud

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	uicanvas "github.com/nathabonfim59/fazai/internal/ui/canvas"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

func testRect() core.Annotation {
	return core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: 100, Y: 100, W: 200, H: 100}}
}

// drawRig is a rig with one 800×600 display "A" at dpi and drawings shown.
func drawRig(t *testing.T, dpi int) *testRig {
	t.Helper()
	r := newRig(t)
	if err := r.o.setDisplays([]display{display1(t, "A", 0, 0, dpi)}); err != nil {
		t.Fatal(err)
	}
	if err := r.o.setShow(true); err != nil {
		t.Fatal(err)
	}
	return r
}

// tickNow pumps queued changes and ticks at the rig's clock.
func (r *testRig) tickNow(t *testing.T) time.Time {
	t.Helper()
	r.loop.pump()
	next, err := r.o.tick(r.clock.now())
	if err != nil {
		t.Fatal(err)
	}
	return next
}

// alphaAt is the frame's alpha at display device pixel (x, y), 0 outside it.
func alphaAt(s *fakeSurface, x, y int) uint8 {
	cx, cy := x-s.x, y-s.y
	if cx < 0 || cy < 0 || cx >= s.frame.w || cy >= s.frame.h {
		return 0
	}
	return pixelAt(&s.frame, cx, cy)[3]
}

func TestAnnotationDrawsOnTick(t *testing.T) {
	r := drawRig(t, 96)
	if id := r.o.Annotate(testRect()); id == "" {
		t.Fatal("no id")
	}
	if next := r.tickNow(t); !next.IsZero() {
		t.Fatalf("static annotation asks for a tick at %v", next)
	}
	if len(r.passives) != 1 {
		t.Fatalf("%d surfaces made, want 1", len(r.passives))
	}
	p := r.passives[0]
	if !p.visible || !p.pass || p.presents != 1 {
		t.Fatalf("visible %v pass %v presents %d", p.visible, p.pass, p.presents)
	}
	if i, j := slices.Index(p.log, "present"), slices.Index(p.log, "visible true"); i < 0 || j < i {
		t.Fatalf("log %v: the first frame must be presented before the show", p.log)
	}
	if a := alphaAt(p, 100, 150); a != 0xff {
		t.Fatalf("stroke alpha %d, want opaque", a)
	}
	if a := alphaAt(p, 200, 150); a != 0 {
		t.Fatalf("interior alpha %d, want clear", a)
	}
	r.tickNow(t)
	if p.presents != 1 {
		t.Fatal("an unchanged scene was redrawn")
	}
}

func TestDrawingsWaitForShowOverlay(t *testing.T) {
	r := newRig(t)
	if err := r.o.setDisplays([]display{display1(t, "A", 0, 0, 96)}); err != nil {
		t.Fatal(err)
	}
	r.o.Annotate(testRect())
	r.o.Pulse(desktop.Point{X: 10, Y: 10}, core.PulseClick)
	r.tickNow(t)
	if len(r.passives) != 0 {
		t.Fatal("drew while ShowOverlay is off")
	}
}

func TestShowOverlayOffDropsAndHides(t *testing.T) {
	r := drawRig(t, 96)
	r.o.Annotate(testRect())
	r.tickNow(t)
	p := r.passives[0]
	if err := r.o.setShow(false); err != nil {
		t.Fatal(err)
	}
	r.tickNow(t)
	if p.visible {
		t.Fatal("still shown with ShowOverlay off")
	}
	if err := r.o.setShow(true); err != nil {
		t.Fatal(err)
	}
	r.tickNow(t)
	if p.visible {
		t.Fatal("annotations dropped by ShowOverlay off came back")
	}
}

func TestAnnotationTTL(t *testing.T) {
	r := drawRig(t, 96)
	start := r.clock.now()
	a := testRect()
	a.TTL = 2 * time.Second
	r.o.Annotate(a)
	if next := r.tickNow(t); !next.Equal(start.Add(2 * time.Second)) {
		t.Fatalf("next = %v, want the TTL", next)
	}
	r.clock.set(start.Add(2 * time.Second))
	if next := r.tickNow(t); !next.IsZero() {
		t.Fatalf("next = %v after expiry", next)
	}
	if r.passives[0].visible || len(r.o.draw.live) != 0 {
		t.Fatal("expired annotation still shown or counted")
	}
}

func TestClearAndEndTurn(t *testing.T) {
	r := drawRig(t, 96)
	id1 := r.o.Annotate(testRect())
	b := testRect()
	b.Rect.X = 400
	r.o.Annotate(b)
	r.tickNow(t)
	p := r.passives[0]
	r.o.ClearAnnotations(id1)
	r.tickNow(t)
	if !p.visible || alphaAt(p, 100, 150) != 0 || alphaAt(p, 400, 150) == 0 {
		t.Fatal("clearing one annotation did not leave exactly the other")
	}
	r.o.Pulse(desktop.Point{X: 50, Y: 50}, core.PulseClick)
	r.loop.pump()
	if err := r.o.endTurn(); err != nil {
		t.Fatal(err)
	}
	if next := r.tickNow(t); !next.IsZero() {
		t.Fatal("pulse survived the end of the turn")
	}
	for _, s := range r.passives {
		if s.visible {
			t.Fatal("drawing survived the end of the turn")
		}
	}
	r.o.Annotate(testRect())
	r.o.ClearAnnotations("")
	r.tickNow(t)
	if p.visible {
		t.Fatal("clear all left a drawing")
	}
}

func TestPulseLifetime(t *testing.T) {
	r := drawRig(t, 96)
	start := r.clock.now()
	r.o.Pulse(desktop.Point{X: 400, Y: 300}, core.PulseClick)
	if next := r.tickNow(t); !next.Equal(start.Add(pulseFrame)) {
		t.Fatalf("next = %v, want one frame", next)
	}
	rings := r.passives[0]
	if !rings.visible || !rings.pass {
		t.Fatal("ring layer not shown")
	}
	r.clock.set(start.Add(scene.PulseDuration / 3))
	r.tickNow(t)
	if rings.presents < 2 {
		t.Fatal("ring not redrawn on a frame")
	}
	drawn := false
	for i := 3; i < len(rings.frame.pix); i += 4 {
		drawn = drawn || rings.frame.pix[i] != 0
	}
	if !drawn {
		t.Fatal("ring frame is empty mid-pulse")
	}
	r.clock.set(start.Add(scene.PulseDuration))
	if next := r.tickNow(t); !next.IsZero() {
		t.Fatalf("next = %v after the pulse ended", next)
	}
	if rings.visible {
		t.Fatal("ring layer shown after the pulse ended")
	}
}

func TestPulsesAndAnnotationsAreBounded(t *testing.T) {
	r := drawRig(t, 96)
	for i := range maxPulses + 8 {
		r.o.Pulse(desktop.Point{X: float64(10 * i), Y: 10}, core.PulseClick)
	}
	var ids []string
	for i := range maxAnnotations + 6 {
		a := testRect()
		a.Rect.X = float64(i)
		ids = append(ids, r.o.Annotate(a))
	}
	r.loop.pump()
	if n := r.o.draw.model.RingCap(); n != maxPulses {
		t.Fatalf("%d pulses run, want %d", n, maxPulses)
	}
	list := r.o.draw.model.List("A")
	if len(list.Items) != maxAnnotations || len(r.o.draw.live) != maxAnnotations {
		t.Fatalf("%d annotations kept (%d counted), want %d", len(list.Items), len(r.o.draw.live), maxAnnotations)
	}
	if list.Items[0].ID != ids[6] {
		t.Fatalf("oldest kept is %s, want %s", list.Items[0].ID, ids[6])
	}
	// Replacing an id does not count twice.
	a := testRect()
	r.o.draw.annotate(ids[len(ids)-1], a, r.clock.now())
	if len(r.o.draw.live) != maxAnnotations {
		t.Fatal("a replaced annotation was counted again")
	}
}

// strokeRun counts the pixels a frame paints across row y.
func strokeRun(s *fakeSurface, y int) int {
	n := 0
	for x := range s.frame.w {
		if pixelAt(&s.frame, x, y-s.y)[3] != 0 {
			n++
		}
	}
	return n
}

func TestStrokesFollowDPI(t *testing.T) {
	runs := map[int]int{}
	for _, dpi := range []int{96, 144, 192} {
		r := drawRig(t, dpi)
		r.o.Annotate(testRect())
		r.tickNow(t)
		runs[dpi] = strokeRun(r.passives[0], 150)
	}
	// Two vertical edges per row, each a halo devf(StrokeHalo) wide plus antialiasing.
	if !(runs[96] < runs[144] && runs[144] < runs[192]) || runs[192] < 2*runs[96]-4 {
		t.Fatalf("stroke widths %v do not follow the DPI", runs)
	}
}

func TestLabelStaysInsideItsDisplay(t *testing.T) {
	for _, dpi := range []int{96, 120, 192} {
		t.Run(fmt.Sprint(dpi), func(t *testing.T) {
			r := drawRig(t, dpi)
			long := strings.Repeat("Verificar a configuração do servidor ", 200)
			r.o.Annotate(core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 795, Y: 595}, Text: long, Color: "warn"})
			r.tickNow(t)
			p := r.passives[0]
			if !p.visible || p.x < 0 || p.y < 0 || p.x+p.frame.w > 800 || p.y+p.frame.h > 600 {
				t.Fatalf("label frame %d×%d at (%d, %d) leaves the display", p.frame.w, p.frame.h, p.x, p.y)
			}
			if r.texts != 1 {
				t.Fatalf("%d font sets made, want 1", r.texts)
			}
		})
	}
}

func TestLabelLayoutWrapsAndCuts(t *testing.T) {
	sc := mustScale(t, 96)
	c := newCells(t, 96)
	it := scene.Item{Kind: core.AnnLabel, From: desktop.Point{X: 10, Y: 10}, Text: strings.Repeat("word ", 500)}
	l, err := measureLabel(it, 800, 200, sc, c)
	if err != nil {
		t.Fatal(err)
	}
	ls := []annLabel{l}
	if err := rasterizeLabels(ls, c); err != nil {
		t.Fatal(err)
	}
	l = ls[0]
	if l.plate.w() > sc.dev(uicanvas.LabelWrapW)+2*l.padX+1 {
		t.Fatalf("plate %d wide, past the wrap width", l.plate.w())
	}
	if l.plate.y1 > 200 || len(l.lines) < 2 {
		t.Fatalf("plate %v with %d lines: want several lines inside the display", l.plate, len(l.lines))
	}
	if len(c.drawn) == 0 {
		t.Fatal("no line rasterized")
	}
	last := ""
	for s := range c.drawn {
		if strings.HasSuffix(s, ellipsis) {
			last = s
		}
	}
	if last == "" {
		t.Fatal("cut text has no ellipsis")
	}
	// Placement flips to stay inside, near every corner.
	for _, a := range []desktop.Point{{X: 0, Y: 0}, {X: 799, Y: 0}, {X: 0, Y: 199}, {X: 799, Y: 199}} {
		it.From, it.Text = a, "short"
		l, err := measureLabel(it, 800, 200, sc, c)
		if err != nil {
			t.Fatal(err)
		}
		if l.plate.x0 < 0 || l.plate.y0 < 0 || l.plate.x1 > 800 || l.plate.y1 > 200 {
			t.Fatalf("anchor %v: plate %v outside", a, l.plate)
		}
	}
}

func TestLabelMeasureFailureIsReported(t *testing.T) {
	c := newCells(t, 96)
	c.measureErr = errFake
	it := scene.Item{Kind: core.AnnLabel, From: desktop.Point{X: 10, Y: 10}, Text: "hello"}
	if _, err := measureLabel(it, 800, 600, mustScale(t, 96), c); !errors.Is(err, errFake) {
		t.Fatalf("err = %v", err)
	}
	c = newCells(t, 96)
	c.drawErr = errFake
	l, err := measureLabel(it, 800, 600, mustScale(t, 96), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := rasterizeLabels([]annLabel{l}, c); !errors.Is(err, errFake) {
		t.Fatalf("draw err = %v", err)
	}
}

func TestFontsFollowTheDisplayDPI(t *testing.T) {
	r := drawRig(t, 96)
	r.o.Annotate(core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 100, Y: 100}, Text: "here"})
	r.tickNow(t)
	if err := r.o.setDisplays([]display{display1(t, "A", 0, 0, 144)}); err != nil {
		t.Fatal(err)
	}
	r.tickNow(t)
	if r.texts != 2 || r.textsOff != 1 {
		t.Fatalf("fonts made %d closed %d, want a new set for the new DPI", r.texts, r.textsOff)
	}
}

func TestDimLeavesHighlightHolesClear(t *testing.T) {
	r := drawRig(t, 96)
	r.o.Annotate(core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 200, Y: 200, W: 100, H: 100}})
	r.o.Annotate(core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 250, Y: 250, W: 100, H: 100}})
	r.tickNow(t)
	p := r.passives[0]
	if p.x != 0 || p.y != 0 || p.frame.w != 800 || p.frame.h != 600 {
		t.Fatal("dim does not cover the display")
	}
	if a, want := alphaAt(p, 10, 10), tint(style.HUDPlate, uicanvas.DimAlpha)[3]; a != want {
		t.Fatalf("dim alpha %d, want %d", a, want)
	}
	for _, pt := range [][2]int{{220, 220}, {275, 275}, {330, 330}} {
		if a := alphaAt(p, pt[0], pt[1]); a != 0 {
			t.Fatalf("hole pixel %v alpha %d, want clear", pt, a)
		}
	}
}

func TestDisplaysAreValidatedAndFollowed(t *testing.T) {
	r := drawRig(t, 96)
	bad := [][]display{
		{display1(t, "A", 0, 0, 96), display1(t, "A", 800, 0, 96)},
		{{Out: desktop.Output{Name: "B"}, Sc: mustScale(t, 96)}},
		{{Out: desktop.Output{Name: ""}, Dev: pxRect{0, 0, 10, 10}, Sc: mustScale(t, 96)}},
		{{Out: desktop.Output{Name: "C"}, Dev: pxRect{0, 0, 10, 10}}},
	}
	for i, ds := range bad {
		if err := r.o.setDisplays(ds); err == nil {
			t.Fatalf("bad layout %d accepted", i)
		}
	}
	// A display left of the primary: signed device origins.
	if err := r.o.setDisplays([]display{display1(t, "L", -800, -100, 96)}); err != nil {
		t.Fatal(err)
	}
	r.o.Annotate(core.Annotation{Kind: core.AnnRect, Rect: desktop.Rect{X: -700, Y: 0, W: 100, H: 100}})
	r.tickNow(t)
	p := r.passives[len(r.passives)-1]
	if p.x >= 0 || p.y >= 0 || alphaAt(p, -700, 50) != 0xff {
		t.Fatalf("frame at (%d, %d): want the stroke at its signed position", p.x, p.y)
	}
	if err := r.o.setDisplays(nil); err != nil {
		t.Fatal(err)
	}
	if p.destroyed != 1 || len(r.o.surfaces) != 0 {
		t.Fatal("a removed display kept its surface")
	}
}

func TestCloseFreesDrawingsAndDropsQueuedWork(t *testing.T) {
	r := drawRig(t, 96)
	r.o.Annotate(core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 100, Y: 100}, Text: "here"})
	r.o.Pulse(desktop.Point{X: 300, Y: 300}, core.PulseClick)
	r.tickNow(t)
	r.o.Annotate(testRect()) // queued, never run
	if err := r.o.close(); err != nil {
		t.Fatal(err)
	}
	r.loop.pump()
	for _, s := range r.passives {
		if s.destroyed != 1 || s.visible {
			t.Fatal("overlay surface not hidden and destroyed once")
		}
	}
	if r.textsOff != r.texts {
		t.Fatal("fonts leaked")
	}
	if _, err := r.o.tick(r.clock.now()); !errors.Is(err, errOverlayClosed) {
		t.Fatalf("tick after close: %v", err)
	}
	if err := r.o.setShow(true); !errors.Is(err, errOverlayClosed) {
		t.Fatal("setShow after close")
	}
	if _, err := r.o.register(rolePassive, r.surface()); !errors.Is(err, errOverlayClosed) {
		t.Fatal("register after close")
	}
}

func TestDrawFailuresAreReportedAndRetried(t *testing.T) {
	r := drawRig(t, 96)
	r.passErr = errFake
	r.o.Annotate(testRect())
	r.loop.pump()
	if _, err := r.o.tick(r.clock.now()); !errors.Is(err, errFake) {
		t.Fatalf("surface failure: %v", err)
	}
	r.passErr = nil
	r.tickNow(t)
	if len(r.passives) != 1 || !r.passives[0].visible {
		t.Fatal("not retried after the failure")
	}
	p := r.passives[0]
	p.presErr = errFake
	r.o.ClearAnnotations("")
	r.o.Annotate(testRect())
	r.loop.pump()
	if _, err := r.o.tick(r.clock.now()); !errors.Is(err, errFake) {
		t.Fatalf("present failure: %v", err)
	}
	if p.visible {
		t.Fatal("a stale frame stayed shown after a failed present")
	}
}

func TestDrawingsStayOutOfCaptures(t *testing.T) {
	r := drawRig(t, 96)
	r.o.Annotate(testRect())
	r.tickNow(t)
	marks := r.passives[0]
	r.plat.failExcluding(marks.h, errFake)
	g := r.held(t, context.Background(), guardCapture, nil)
	if marks.visible {
		t.Fatal("annotation shown in a capture")
	}
	// A pulse during the capture makes a new surface: it stays hidden too.
	r.o.Pulse(desktop.Point{X: 400, Y: 300}, core.PulseClick)
	r.tickNow(t)
	rings := r.passives[1]
	if rings.visible || rings.presents == 0 {
		t.Fatalf("ring visible %v presents %d: want drawn but hidden", rings.visible, rings.presents)
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !marks.visible || !rings.visible {
		t.Fatal("drawings not restored")
	}
}

func TestPaintIsAllocationFree(t *testing.T) {
	sc := mustScale(t, 144)
	m := scene.New()
	m.SetOutputs([]desktop.Output{{Name: "A", Logical: desktop.Rect{W: 800, H: 600}, Scale: 1}})
	now := time.Unix(0, 0)
	m.Add("1", testRect(), now)
	m.Add("2", core.Annotation{Kind: core.AnnCircle, Rect: desktop.Rect{X: 300, Y: 300, W: 80, H: 40}}, now)
	m.Add("3", core.Annotation{Kind: core.AnnArrow, From: desktop.Point{X: 10, Y: 10}, To: desktop.Point{X: 200, Y: 90}}, now)
	m.Add("4", core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 500, Y: 400, W: 50, H: 50}}, now)
	m.Add("5", core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 600, Y: 100}, Text: "Clique aqui"}, now)
	m.Pulse(desktop.Point{X: 100, Y: 100}, core.PulseClick, now)
	list := m.List("A")
	box, labels, err := layoutMarks(list, 800, 600, sc, newCells(t, 144))
	if err != nil {
		t.Fatal(err)
	}
	var c canvas
	if err := c.resize(box.w(), box.h()); err != nil {
		t.Fatal(err)
	}
	rings := m.Rings("A", now.Add(scene.PulseDuration/2), make([]scene.Ring, 0, 4))
	if len(rings) != 1 {
		t.Fatal("no ring sample")
	}
	if n := testing.AllocsPerRun(5, func() {
		paintMarks(&c, box.x0, box.y0, list, labels, sc)
		paintRings(&c, box.x0, box.y0, rings, sc)
	}); n != 0 {
		t.Fatalf("paint allocates %v times", n)
	}
}

func TestRingsBoxHoldsStillWhileRingsGrow(t *testing.T) {
	sc := mustScale(t, 192)
	m := scene.New()
	m.SetOutputs([]desktop.Output{{Name: "A", Logical: desktop.Rect{W: 800, H: 600}, Scale: 1}})
	start := time.Unix(0, 0)
	m.Pulse(desktop.Point{X: 400, Y: 300}, core.PulseClick, start)
	var first pxRect
	for i := range 5 {
		rings := m.Rings("A", start.Add(time.Duration(i)*scene.PulseDuration/5), nil)
		box := ringsBox(rings, 800, 600, sc)
		if i == 0 {
			first = box
		}
		if box != first {
			t.Fatalf("box %v moved from %v", box, first)
		}
		for _, rg := range rings {
			if reach := ringRadius(rg, sc) + sc.devf(uicanvas.StrokeHalo)/2; 400-reach < float64(box.x0) || 400+reach > float64(box.x1) {
				t.Fatalf("ring radius %v outside box %v", ringRadius(rg, sc), box)
			}
		}
	}
	if first.w() < int(2*scene.PulseRadius*2) {
		t.Fatalf("box %v too small for a 2× ring", first)
	}
}

func TestTintIsPremultiplied(t *testing.T) {
	p := tint(annRoles[scene.ColorAccent], 0.5)
	if p[3] != 128 || p[0] > p[3] || p[1] > p[3] || p[2] > p[3] {
		t.Fatalf("tint %v is not premultiplied at half alpha", p)
	}
	if tint(annRoles[0], 0) != (premul{}) || tint(annRoles[0], 2)[3] != 0xff {
		t.Fatal("tint does not clamp")
	}
	if annRole(scene.Color(99)) != annRoles[scene.ColorAccent] {
		t.Fatal("unknown role is not the accent")
	}
}

func TestDisplayCountGrowsShrinksAndResets(t *testing.T) {
	r := newRig(t)
	layouts := [][]string{{"A"}, {"A", "B", "C"}, {"C"}, {"B", "C", "D", "E"}, nil, {"A"}}
	for _, names := range layouts {
		var ds []display
		for i, n := range names {
			ds = append(ds, display1(t, n, i*800, 0, 96))
		}
		if err := r.o.setDisplays(ds); err != nil {
			t.Fatalf("%v: %v", names, err)
		}
		if len(r.o.draw.views) != len(names) {
			t.Fatalf("%v: %d views", names, len(r.o.draw.views))
		}
		for i, v := range r.o.draw.views {
			if v == nil || v.d.Out.Name != names[i] {
				t.Fatalf("%v: view %d is %v", names, i, v)
			}
		}
	}
	// A kept display keeps its view and surfaces.
	if err := r.o.setShow(true); err != nil {
		t.Fatal(err)
	}
	r.o.Annotate(testRect())
	r.tickNow(t)
	v := r.o.draw.views[0]
	if err := r.o.setDisplays([]display{display1(t, "A", 0, 0, 96), display1(t, "B", 800, 0, 96)}); err != nil {
		t.Fatal(err)
	}
	if r.o.draw.views[0] != v || r.passives[0].destroyed != 0 {
		t.Fatal("a kept display lost its view")
	}
}

func TestOversizedDrawingIsRefusedWithoutAllocating(t *testing.T) {
	r := newRig(t)
	huge := display{
		Out: desktop.Output{Name: "8K", Logical: desktop.Rect{W: 7680, H: 4320}, Scale: 1},
		Dev: pxRect{0, 0, 7680, 4320},
		Sc:  mustScale(t, 192),
	}
	if err := r.o.setDisplays([]display{huge}); err != nil {
		t.Fatalf("an 8K display was refused: %v", err)
	}
	if err := r.o.setShow(true); err != nil {
		t.Fatal(err)
	}
	// A small mark still draws on the large display.
	r.o.Annotate(testRect())
	r.tickNow(t)
	if len(r.passives) != 1 || !r.passives[0].visible {
		t.Fatal("small mark not drawn on a large display")
	}
	// A highlight dims the whole display: past the layer bounds, refused once.
	r.o.Annotate(core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 10, Y: 10, W: 10, H: 10}})
	r.loop.pump()
	if _, err := r.o.tick(r.clock.now()); !errors.Is(err, errDrawingTooLarge) {
		t.Fatalf("err = %v, want the drawing refused", err)
	}
	if r.passives[0].visible || cap(r.o.draw.views[0].marks.c.pix) > maxCanvasBytes {
		t.Fatal("refused drawing shown or allocated")
	}
	if _, err := r.o.tick(r.clock.now()); err != nil {
		t.Fatalf("refusal repeated on an unchanged scene: %v", err)
	}
}

func TestPulseFramesDoNotRedoMarks(t *testing.T) {
	r := drawRig(t, 96)
	r.o.Annotate(core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 100, Y: 100}, Text: "here"})
	r.o.Pulse(desktop.Point{X: 400, Y: 300}, core.PulseClick)
	start := r.clock.now()
	r.tickNow(t)
	marks := r.passives[0]
	draws, presents := r.cells.draws, marks.presents
	for i := 1; i < 10; i++ {
		r.clock.set(start.Add(time.Duration(i) * pulseFrame))
		r.tickNow(t)
	}
	if r.cells.draws != draws || marks.presents != presents {
		t.Fatalf("ring frames redrew the marks: draws %d→%d presents %d→%d", draws, r.cells.draws, presents, marks.presents)
	}
}

// countedLine counts distance evaluations of a stroke.
type countedLine struct {
	arrowLine
	n *int
}

func (c countedLine) dist(x, y float64) float64 {
	*c.n++
	return c.arrowLine.dist(x, y)
}

func TestStrokeWorkFollowsItsFootprint(t *testing.T) {
	var c canvas
	if err := c.resize(4000, 3000); err != nil {
		t.Fatal(err)
	}
	clear(c.pix)
	it := scene.Item{Kind: core.AnnArrow, From: desktop.Point{X: 10, Y: 10}, To: desktop.Point{X: 3900, Y: 2900}}
	it.HeadL, it.HeadR = desktop.Point{X: 3880, Y: 2870}, desktop.Point{X: 3870, Y: 2890}
	n := 0
	strokeShape(&c, countedLine{arrowOf(it, 0, 0), &n}, 14, premul{0, 0, 0, 0xff})
	if area := 4000 * 3000; n == 0 || n > area/50 {
		t.Fatalf("%d distance evaluations for a %d px bounding box", n, area)
	}
	// Every pixel along the shaft is covered.
	for x := 100; x < 3800; x += 97 {
		y := 10 + (x-10)*2890/3890
		if pixelAt(&c, x, y)[3] != 0xff {
			t.Fatalf("shaft gap at (%d, %d)", x, y)
		}
	}
}

func TestStrokeSpansCoverEveryShape(t *testing.T) {
	// The footprint walk must paint exactly what a full bounding box scan would.
	shapes := []func(c *canvas, lw float64){
		func(c *canvas, lw float64) { strokeShape(c, ellipseLine{150, 100, 120, 30}, lw, premul{0, 0, 0, 0xff}) },
		func(c *canvas, lw float64) { strokeShape(c, circleLine(150, 100, 60.3), lw, premul{0, 0, 0, 0xff}) },
		func(c *canvas, lw float64) {
			strokeShape(c, roundRectLine{roundRect{150, 100, 100, 60, 6}}, lw, premul{0, 0, 0, 0xff})
		},
		func(c *canvas, lw float64) {
			it := scene.Item{From: desktop.Point{X: 20, Y: 180}, To: desktop.Point{X: 280, Y: 20}, HeadL: desktop.Point{X: 270, Y: 40}, HeadR: desktop.Point{X: 255, Y: 25}}
			strokeShape(c, arrowOf(it, 0, 0), lw, premul{0, 0, 0, 0xff})
		},
	}
	for i, draw := range shapes {
		for _, lw := range []float64{3, 7, 14} {
			var got canvas
			if err := got.resize(300, 200); err != nil {
				t.Fatal(err)
			}
			clear(got.pix)
			draw(&got, lw)
			want := bruteStroke(t, i, lw)
			for p := 3; p < len(got.pix); p += 4 {
				if got.pix[p] != want.pix[p] {
					t.Fatalf("shape %d lw %v: pixel %d alpha %d, full scan %d", i, lw, p/4, got.pix[p], want.pix[p])
				}
			}
		}
	}
}

// bruteStroke paints shape i by scanning every pixel of the canvas.
func bruteStroke(t *testing.T, i int, lw float64) *canvas {
	var c canvas
	if err := c.resize(300, 200); err != nil {
		t.Fatal(err)
	}
	clear(c.pix)
	it := scene.Item{From: desktop.Point{X: 20, Y: 180}, To: desktop.Point{X: 280, Y: 20}, HeadL: desktop.Point{X: 270, Y: 40}, HeadR: desktop.Point{X: 255, Y: 25}}
	dists := []func(x, y float64) float64{
		ellipseLine{150, 100, 120, 30}.dist,
		circleLine(150, 100, 60.3).dist,
		roundRectLine{roundRect{150, 100, 100, 60, 6}}.dist,
		arrowOf(it, 0, 0).dist,
	}
	half := lw/2 + 0.5
	for y := range c.h {
		for x := range c.w {
			c.over((y*c.w+x)*4, premul{0, 0, 0, 0xff}, coverage(half-dists[i](float64(x)+0.5, float64(y)+0.5)))
		}
	}
	return &c
}

func TestDimHolesHaveAntialiasedEdges(t *testing.T) {
	var c canvas
	if err := c.resize(100, 100); err != nil {
		t.Fatal(err)
	}
	clear(c.pix)
	p := premul{0, 0, 0, 200}
	c.dim([]desktop.Rect{{X: 20.5, Y: 20, W: 30, H: 30}, {X: 40, Y: 40, W: 30, H: 30}}, 0, 0, p)
	if a := pixelAt(&c, 5, 5)[3]; a != 200 {
		t.Fatalf("dim alpha %d", a)
	}
	if a := pixelAt(&c, 30, 30)[3]; a != 0 {
		t.Fatalf("hole alpha %d", a)
	}
	if a := pixelAt(&c, 45, 45)[3]; a != 0 {
		t.Fatalf("overlap of holes alpha %d, want clear", a)
	}
	if a := pixelAt(&c, 20, 30)[3]; a != 100 {
		t.Fatalf("half-covered edge alpha %d, want 100", a)
	}
}

func TestRefusalWithAFailedHideIsRetried(t *testing.T) {
	r := newRig(t)
	huge := display{
		Out: desktop.Output{Name: "8K", Logical: desktop.Rect{W: 7680, H: 4320}, Scale: 1},
		Dev: pxRect{0, 0, 7680, 4320},
		Sc:  mustScale(t, 192),
	}
	if err := r.o.setDisplays([]display{huge}); err != nil {
		t.Fatal(err)
	}
	if err := r.o.setShow(true); err != nil {
		t.Fatal(err)
	}
	r.o.Annotate(testRect())
	r.tickNow(t)
	marks := r.passives[0]
	marks.visErr = errFake
	r.o.Annotate(core.Annotation{Kind: core.AnnHighlight, Rect: desktop.Rect{X: 10, Y: 10, W: 10, H: 10}})
	r.loop.pump()
	_, err := r.o.tick(r.clock.now())
	if !errors.Is(err, errDrawingTooLarge) || !errors.Is(err, errFake) || onlyWarnings(err) {
		t.Fatalf("err = %v, want the refusal and the failed hide, which stays fatal", err)
	}
	if !marks.visible {
		t.Fatal("fake should still show the stale frame after its hide failed")
	}
	marks.visErr = nil
	if _, err := r.o.tick(r.clock.now()); !errors.Is(err, errDrawingTooLarge) || !onlyWarnings(err) {
		t.Fatalf("retry err = %v, want the refusal again, as a warning", err)
	}
	if marks.visible {
		t.Fatal("stale frame left on screen after the hide could succeed")
	}
}

func TestDimMatchesAFullHoleScan(t *testing.T) {
	holes := []desktop.Rect{
		{X: 10.25, Y: 12.75, W: 30.5, H: 20.25},
		{X: 30.6, Y: 25.1, W: 25.3, H: 30.7},
		{X: 31, Y: 26, W: 0.4, H: 0.6}, // smaller than a pixel, inside the second
		{X: 50.5, Y: 5.5, W: 15, H: 60},
	}
	p := premul{20, 20, 20, 115}
	for _, off := range [][2]float64{{0, 0}, {3, -2}} {
		var c canvas
		if err := c.resize(80, 70); err != nil {
			t.Fatal(err)
		}
		clear(c.pix)
		c.dim(holes, off[0], off[1], p)
		for y := range c.h {
			for x := range c.w {
				fx, fy := float64(x)+off[0], float64(y)+off[1]
				open := 0.0
				for _, h := range holes {
					open = max(open, cover1(fx, h.X, h.X+h.W)*cover1(fy, h.Y, h.Y+h.H))
				}
				cov := coverage(1 - open)
				var want premul
				for k := range 4 {
					want[k] = uint8(div255(uint32(p[k]) * cov))
				}
				// The scan works in shifted coordinates, so rounding may differ by one level.
				got := pixelAt(&c, x, y)
				for k := range 4 {
					if d := int(got[k]) - int(want[k]); d < -1 || d > 1 {
						t.Fatalf("offset %v pixel (%d, %d) = %v, full scan %v", off, x, y, got, want)
					}
				}
			}
		}
	}
}

func TestLabelMasksAreBoundedBeforeAllocation(t *testing.T) {
	sc := mustScale(t, 288)
	c := newCells(t, 288)
	m := scene.New()
	// At 3× each label holds about 32 lines of about 1100 × 60 px: 2 MB of masks, over 120 MB
	// for 64 stacked on one anchor, while their shared plate is a small drawing.
	m.SetOutputs([]desktop.Output{{Name: "A", Logical: desktop.Rect{W: 3500, H: 2000}, Scale: 1}})
	long := strings.Repeat("Rechnungsprüfungsausschuss ", 200)
	for i := range maxAnnotations {
		m.Add(fmt.Sprint(i), core.Annotation{Kind: core.AnnLabel, From: desktop.Point{X: 1000, Y: 700}, Text: long}, time.Unix(0, 0))
	}
	_, _, err := layoutMarks(m.List("A"), 3500, 2000, sc, c)
	if !errors.Is(err, errDrawingTooLarge) || !onlyWarnings(err) {
		t.Fatalf("err = %v, want stacked label masks refused as a warning", err)
	}
	if c.draws != 0 {
		t.Fatalf("%d lines rasterized before the refusal", c.draws)
	}
}
