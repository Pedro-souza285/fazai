package canvas

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// fakePlatform is a monitor list with hotplug, and windows that record what the set asked.
type fakePlatform struct {
	t        *testing.T
	mons     []monitor
	changed  func()
	watching bool
	windows  []*fakeWindow
	newErr   error

	// earlyTick makes a window tick from inside newWindow, before the set has its handle.
	earlyTick bool
}

func newFake(t *testing.T, mons ...monitor) *fakePlatform { return &fakePlatform{t: t, mons: mons} }

func (p *fakePlatform) monitors() []monitor { return append([]monitor(nil), p.mons...) }

func (p *fakePlatform) watch(changed func()) func() {
	p.changed, p.watching = changed, true
	return func() { p.changed, p.watching = nil, false }
}

func (p *fakePlatform) newWindow(m monitor, h hooks) (window, error) {
	if p.newErr != nil {
		return nil, p.newErr
	}
	w := &fakeWindow{t: p.t, mon: m, h: h}
	p.windows = append(p.windows, w)
	if p.earlyTick {
		h.tick(1)
	}
	return w, nil
}

// plug replaces the monitor list and fires the platform's change notification.
func (p *fakePlatform) plug(mons ...monitor) {
	p.mons = mons
	if p.changed != nil {
		p.changed()
	}
}

func (p *fakePlatform) live() []*fakeWindow {
	var out []*fakeWindow
	for _, w := range p.windows {
		if !w.destroyed {
			out = append(out, w)
		}
	}
	return out
}

type fakeWindow struct {
	t         *testing.T
	mon       monitor
	h         hooks
	visible   bool
	ticking   bool
	draws     int
	destroyed bool
	log       []bool // every setVisible argument
}

func (w *fakeWindow) alive(call string) {
	w.t.Helper()
	if w.destroyed {
		w.t.Errorf("%s on a destroyed window of %v", call, w.mon.id)
	}
}

func (w *fakeWindow) setVisible(on bool) {
	w.alive("setVisible")
	w.visible = on
	w.log = append(w.log, on)
}
func (w *fakeWindow) setTicking(on bool) { w.alive("setTicking"); w.ticking = on }
func (w *fakeWindow) queueDraw()         { w.alive("queueDraw"); w.draws++ }
func (w *fakeWindow) destroy() {
	if w.destroyed {
		w.t.Errorf("window of %v destroyed twice", w.mon.id)
	}
	w.destroyed = true
}

func mon(id uintptr, connector string, x, y, w, h, scale float64) monitor {
	return monitor{
		id:   id,
		base: baseKey(connector, ""),
		out:  desktop.Output{Logical: desktop.Rect{X: x, Y: y, W: w, H: h}, Scale: scale},
	}
}

func names(outs []desktop.Output) []string {
	var n []string
	for _, o := range outs {
		n = append(n, o.Name)
	}
	return n
}

// recorder collects Changed calls.
type recorder struct{ calls [][]desktop.Output }

func (r *recorder) cb() Callbacks {
	return Callbacks{Changed: func(outs []desktop.Output) { r.calls = append(r.calls, outs) }}
}

func TestInitialSnapshotIsSilent(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 1920, 1080, 1), mon(2, "DP-2", 1920, 0, 1280, 720, 2))
	var r recorder
	s := newSet(p, r.cb())

	if len(r.calls) != 0 {
		t.Fatalf("Changed called %d times from the constructor", len(r.calls))
	}
	if !p.watching {
		t.Error("the set never subscribed to the platform")
	}
	outs := s.Outputs()
	if got, want := names(outs), []string{"DP-1", "DP-2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("outputs = %v, want %v", got, want)
	}
	if outs[1].Scale != 2 || outs[1].Logical.W != 1280 {
		t.Errorf("second output lost its geometry: %+v", outs[1])
	}
	if len(p.windows) != 0 {
		t.Errorf("%d windows built with nothing visible", len(p.windows))
	}
}

func TestOutputsSortedByPosition(t *testing.T) {
	p := newFake(t,
		mon(1, "C", 1920, 0, 100, 100, 1),
		mon(2, "B", 0, 0, 100, 100, 1),
		mon(3, "A", -1080, 500, 100, 100, 1), // negative origin, below
		mon(4, "D", 0, -500, 100, 100, 1),
	)
	s := newSet(p, Callbacks{})
	if got, want := names(s.Outputs()), []string{"D", "B", "C", "A"}; !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestOutputsAreACopy(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	s := newSet(p, Callbacks{})
	s.Outputs()[0].Name = "mutated"
	if got := s.Outputs()[0].Name; got != "DP-1" {
		t.Errorf("caller mutation leaked into the set: %q", got)
	}
}

func TestNoMonitors(t *testing.T) {
	p := newFake(t)
	var r recorder
	s := newSet(p, r.cb())

	if got := s.Outputs(); len(got) != 0 {
		t.Fatalf("outputs = %v", got)
	}
	if err := s.SetVisible("DP-1", true); !errors.Is(err, ErrUnknownOutput) {
		t.Errorf("SetVisible(true) on no monitors = %v, want ErrUnknownOutput", err)
	}
	if err := s.SetVisible("DP-1", false); err != nil {
		t.Errorf("SetVisible(false) on no monitors = %v, want nil", err)
	}
	s.QueueDraw("DP-1")
	s.SetTicking("DP-1", true)
	if len(p.windows) != 0 {
		t.Errorf("%d windows built with no monitor", len(p.windows))
	}

	// A first monitor arriving later is just a hotplug.
	p.plug(mon(1, "DP-1", 0, 0, 100, 100, 1))
	if len(r.calls) != 1 || !reflect.DeepEqual(names(r.calls[0]), []string{"DP-1"}) {
		t.Errorf("Changed = %v", r.calls)
	}
}

func TestHotplug(t *testing.T) {
	a := mon(1, "DP-1", 0, 0, 1920, 1080, 1)
	b := mon(2, "DP-2", 1920, 0, 1920, 1080, 1)
	p := newFake(t, a)
	var r recorder
	s := newSet(p, r.cb())
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}

	p.plug(a, b)
	if len(r.calls) != 1 || !reflect.DeepEqual(names(r.calls[0]), []string{"DP-1", "DP-2"}) {
		t.Fatalf("after add: %v", r.calls)
	}
	if len(p.windows) != 1 {
		t.Errorf("adding a monitor built %d windows, want the one already shown", len(p.windows))
	}

	p.plug(b)
	if len(r.calls) != 2 || !reflect.DeepEqual(names(r.calls[1]), []string{"DP-2"}) {
		t.Fatalf("after remove: %v", r.calls)
	}
	if n := len(p.live()); n != 0 {
		t.Errorf("%d windows outlived their monitor", n)
	}
	if err := s.SetVisible("DP-1", true); !errors.Is(err, ErrUnknownOutput) {
		t.Errorf("SetVisible on a removed output = %v", err)
	}
	if err := s.SetVisible("DP-1", false); err != nil {
		t.Errorf("hiding a removed output = %v", err)
	}
}

func TestUnchangedNotificationsAreSilent(t *testing.T) {
	a := mon(1, "DP-1", 0, 0, 1920, 1080, 1)
	p := newFake(t, a)
	var r recorder
	s := newSet(p, r.cb())
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}

	// GDK fires several notifies for one change; only a real difference is reported.
	p.plug(a)
	p.plug(a)
	if len(r.calls) != 0 {
		t.Errorf("Changed called for an identical snapshot: %v", r.calls)
	}
	if p.windows[0].draws != 0 {
		t.Errorf("identical snapshot queued %d draws", p.windows[0].draws)
	}
}

func TestGeometryAndScaleChange(t *testing.T) {
	a := mon(1, "DP-1", 0, 0, 1920, 1080, 1)
	p := newFake(t, a)
	var r recorder
	s := newSet(p, r.cb())
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}

	moved := a
	moved.out.Logical = desktop.Rect{X: -2560, Y: 0, W: 2560, H: 1440}
	p.plug(moved)
	if len(r.calls) != 1 || r.calls[0][0].Logical.X != -2560 {
		t.Fatalf("after move: %v", r.calls)
	}
	if p.windows[0].draws != 1 {
		t.Errorf("a geometry change queued %d draws, want 1", p.windows[0].draws)
	}

	scaled := moved
	scaled.out.Scale = 1.5
	p.plug(scaled)
	if len(r.calls) != 2 || r.calls[1][0].Scale != 1.5 || r.calls[1][0].Name != "DP-1" {
		t.Fatalf("after rescale: %v", r.calls)
	}
	if len(p.windows) != 1 {
		t.Errorf("reconfiguration built a second window")
	}
	if !p.windows[0].visible {
		t.Error("reconfiguration hid the window")
	}
}

func TestKeysStayStableWhenMonitorsShift(t *testing.T) {
	// Two panels that report the same connector name.
	a := mon(1, "DP-1", 0, 0, 100, 100, 1)
	b := mon(2, "DP-1", 100, 0, 100, 100, 1)
	p := newFake(t, a, b)
	s := newSet(p, Callbacks{})
	if got, want := names(s.Outputs()), []string{"DP-1", "DP-1#2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}

	// The platform lists them the other way round: nothing is renamed.
	p.plug(b, a)
	byX := map[float64]string{}
	for _, o := range s.Outputs() {
		byX[o.Logical.X] = o.Name
	}
	if byX[0] != "DP-1" || byX[100] != "DP-1#2" {
		t.Errorf("reordering renamed outputs: %v", byX)
	}

	// The first leaves: the second keeps its key, and the freed one is handed out again.
	p.plug(b)
	if got := names(s.Outputs()); !reflect.DeepEqual(got, []string{"DP-1#2"}) {
		t.Fatalf("after removing the first: %v", got)
	}
	c := mon(3, "DP-1", 200, 0, 100, 100, 1)
	p.plug(b, c)
	if got, want := names(s.Outputs()), []string{"DP-1#2", "DP-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after replug: %v, want %v", got, want)
	}
}

func TestMonitorWithoutConnector(t *testing.T) {
	m := monitor{id: 1, base: baseKey("", ""), out: desktop.Output{Scale: 1}}
	n := monitor{id: 2, base: baseKey("", ""), out: desktop.Output{Scale: 1}}
	s := newSet(newFake(t, m, n), Callbacks{})
	if got, want := names(s.Outputs()), []string{fallbackKey, fallbackKey + "#2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("keys = %v, want %v", got, want)
	}
}

func TestWindowsAreBuiltOnDemandAndReused(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1), mon(2, "DP-2", 100, 0, 100, 100, 1))
	s := newSet(p, Callbacks{})

	if err := s.SetVisible("DP-1", false); err != nil {
		t.Fatal(err)
	}
	if len(p.windows) != 0 {
		t.Fatalf("hiding built %d windows", len(p.windows))
	}

	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	if len(p.windows) != 1 || p.windows[0].mon.id != 1 || !p.windows[0].visible {
		t.Fatalf("show built %d windows: %+v", len(p.windows), p.windows)
	}

	// Hide and show again is a remap of the same window, not a new one.
	if err := s.SetVisible("DP-1", false); err != nil {
		t.Fatal(err)
	}
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	if len(p.windows) != 1 {
		t.Errorf("remap built a second window")
	}
	if got, want := p.windows[0].log, []bool{true, false, true}; !reflect.DeepEqual(got, want) {
		t.Errorf("visibility log = %v, want %v", got, want)
	}
	if err := s.SetVisible("DP-2", true); err != nil {
		t.Fatal(err)
	}
	if len(p.windows) != 2 {
		t.Errorf("second output built %d windows in total", len(p.windows))
	}
}

func TestWindowFailureLeavesNothingBehind(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	s := newSet(p, Callbacks{})

	boom := errors.New("no surface")
	p.newErr = boom
	err := s.SetVisible("DP-1", true)
	if !errors.Is(err, boom) {
		t.Fatalf("SetVisible = %v, want it to wrap the platform error", err)
	}
	s.QueueDraw("DP-1")
	s.SetTicking("DP-1", true)

	p.newErr = nil
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(p.windows) != 1 || !p.windows[0].visible {
		t.Fatalf("retry built %d windows", len(p.windows))
	}
	if !p.windows[0].ticking {
		t.Error("ticking requested while the window was missing was dropped")
	}
}

func TestRemovedOutputForgetsIntent(t *testing.T) {
	a := mon(1, "DP-1", 0, 0, 100, 100, 1)
	p := newFake(t, a)
	s := newSet(p, Callbacks{})
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	s.SetTicking("DP-1", true)
	old := p.windows[0]

	p.plug()
	if !old.destroyed {
		t.Fatal("window outlived its monitor")
	}

	// The same connector comes back as a new monitor object: a fresh, hidden output.
	p.plug(mon(2, "DP-1", 0, 0, 100, 100, 1))
	if len(p.windows) != 1 {
		t.Errorf("replug built a window nobody asked for")
	}
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	if len(p.windows) != 2 || p.windows[1] == old {
		t.Fatalf("replug did not get its own window")
	}
	if p.windows[1].ticking {
		t.Error("ticking intent survived the unplug")
	}
}

func TestTicking(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	var ticks []int64
	var outs []desktop.Output
	s := newSet(p, Callbacks{Tick: func(o desktop.Output, micros int64) {
		outs = append(outs, o)
		ticks = append(ticks, micros)
	}})

	// Asked for before the window exists: applied when it is built, not before.
	s.SetTicking("DP-1", true)
	if len(p.windows) != 0 {
		t.Fatal("SetTicking built a window")
	}
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	w := p.windows[0]
	if !w.ticking {
		t.Fatal("pending ticking was not applied to the new window")
	}

	w.h.tick(1000)
	w.h.tick(17667)
	if !reflect.DeepEqual(ticks, []int64{1000, 17667}) || outs[0].Name != "DP-1" {
		t.Errorf("ticks = %v outs = %v", ticks, outs)
	}
	if w.draws != 2 {
		t.Errorf("two ticks queued %d draws", w.draws)
	}

	s.SetTicking("DP-1", false)
	if w.ticking {
		t.Error("ticking was not switched off")
	}

	// A frame that was already queued when the monitor left must not reach the renderer.
	p.plug()
	w.h.tick(30000)
	if len(ticks) != 2 {
		t.Errorf("a stale tick reached the renderer: %v", ticks)
	}
}

func TestTickSeesCurrentGeometry(t *testing.T) {
	a := mon(1, "DP-1", 0, 0, 100, 100, 1)
	p := newFake(t, a)
	var got desktop.Output
	s := newSet(p, Callbacks{Tick: func(o desktop.Output, _ int64) { got = o }})
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	s.SetTicking("DP-1", true)
	b := a
	b.out.Scale = 2
	p.plug(b)

	p.windows[0].h.tick(1)
	if got.Scale != 2 {
		t.Errorf("tick saw scale %v after the output was rescaled", got.Scale)
	}
	if o := p.windows[0].h.output(); o.Scale != 2 || o.Name != "DP-1" {
		t.Errorf("paint hook output = %+v", o)
	}
}

// tickCounter builds a set whose Tick callback counts and runs onTick, with one shown output.
func tickCounter(t *testing.T, onTick func(s *Set, p *fakePlatform)) (*Set, *fakePlatform, *int) {
	t.Helper()
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	var n int
	var s *Set
	s = newSet(p, Callbacks{Tick: func(desktop.Output, int64) {
		n++
		if onTick != nil {
			onTick(s, p)
		}
	}})
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	return s, p, &n
}

func TestTickIgnoredWhenNotTicking(t *testing.T) {
	s, p, n := tickCounter(t, nil)
	w := p.windows[0]

	// A frame can be queued before the renderer switches ticking off (or was never on).
	w.h.tick(1)
	if *n != 0 || w.draws != 0 {
		t.Errorf("tick without ticking: %d callbacks, %d draws", *n, w.draws)
	}

	s.SetTicking("DP-1", true)
	w.h.tick(2)
	if *n != 1 || w.draws != 1 {
		t.Fatalf("tick while ticking: %d callbacks, %d draws", *n, w.draws)
	}

	s.SetTicking("DP-1", false)
	w.h.tick(3)
	if *n != 1 || w.draws != 1 {
		t.Errorf("tick after ticking was switched off: %d callbacks, %d draws", *n, w.draws)
	}
}

func TestTickBeforeTheSetHasTheWindow(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	p.earlyTick = true
	var n int
	s := newSet(p, Callbacks{Tick: func(desktop.Output, int64) { n++ }})
	s.SetTicking("DP-1", true)

	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("a tick from inside newWindow reached the renderer %d times", n)
	}
}

func TestTickCallbackClosesTheSet(t *testing.T) {
	s, p, n := tickCounter(t, func(s *Set, _ *fakePlatform) { s.Close() })
	s.SetTicking("DP-1", true)
	w := p.windows[0]

	w.h.tick(1) // the fake fails the test if the set draws on the destroyed window
	if *n != 1 || !w.destroyed {
		t.Errorf("callbacks = %d destroyed = %v", *n, w.destroyed)
	}
	w.h.tick(2)
	if *n != 1 {
		t.Errorf("a tick after Close reached the renderer")
	}
}

func TestTickCallbackRemovesTheOutput(t *testing.T) {
	s, p, n := tickCounter(t, func(_ *Set, p *fakePlatform) { p.plug() })
	s.SetTicking("DP-1", true)
	w := p.windows[0]

	w.h.tick(1)
	if *n != 1 || !w.destroyed {
		t.Errorf("callbacks = %d destroyed = %v", *n, w.destroyed)
	}
	w.h.tick(2)
	if *n != 1 {
		t.Errorf("a tick after the output left reached the renderer")
	}
}

func TestQueueDrawNeedsAWindow(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	s := newSet(p, Callbacks{})
	s.QueueDraw("DP-1") // never shown: nothing to repaint
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	s.QueueDraw("DP-1")
	s.QueueDraw("DP-9")
	if p.windows[0].draws != 1 {
		t.Errorf("draws = %d, want 1", p.windows[0].draws)
	}
}

func TestChangedMayCallBackIn(t *testing.T) {
	a := mon(1, "DP-1", 0, 0, 100, 100, 1)
	p := newFake(t, a)
	var s *Set
	var calls int
	s = newSet(p, Callbacks{Changed: func(outs []desktop.Output) {
		calls++
		for _, o := range outs {
			if err := s.SetVisible(o.Name, true); err != nil {
				t.Errorf("SetVisible from Changed: %v", err)
			}
		}
	}})

	p.plug(a, mon(2, "DP-2", 100, 0, 100, 100, 1))
	if calls != 1 || len(p.windows) != 2 {
		t.Errorf("calls = %d windows = %d, want 1 and 2", calls, len(p.windows))
	}
}

func TestClose(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1), mon(2, "DP-2", 100, 0, 100, 100, 1))
	var r recorder
	s := newSet(p, r.cb())
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}

	s.Close()
	s.Close()
	if p.watching {
		t.Error("Close left the monitor subscription")
	}
	if n := len(p.live()); n != 0 {
		t.Errorf("%d windows survived Close", n)
	}
	if err := s.SetVisible("DP-1", true); !errors.Is(err, ErrClosed) {
		t.Errorf("SetVisible after Close = %v", err)
	}
	s.QueueDraw("DP-1")
	s.SetTicking("DP-1", true)
	if got := s.Outputs(); len(got) != 0 {
		t.Errorf("outputs after Close = %v", got)
	}

	// A notification that was already on its way must be ignored, not reconcile.
	p.mons = nil
	s.refresh()
	if len(r.calls) != 0 {
		t.Errorf("Changed after Close: %v", r.calls)
	}
}

func TestMappedReportsTheOutputAsLastReported(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1), mon(2, "DP-2", 100, 0, 100, 100, 1))
	var got []desktop.Output
	s := newSet(p, Callbacks{Mapped: func(o desktop.Output) { got = append(got, o) }})
	for _, key := range []string{"DP-1", "DP-2"} {
		if err := s.SetVisible(key, true); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 0 {
		t.Fatalf("Mapped before any window mapped: %v", got)
	}
	a, b := p.windows[0], p.windows[1]
	a.h.mapped()
	b.h.mapped()
	a.h.mapped() // a remap after a capture reports again
	if want := []string{"DP-1", "DP-2", "DP-1"}; !reflect.DeepEqual(names(got), want) {
		t.Fatalf("mapped = %v, want %v", names(got), want)
	}

	// A move is reported with the new geometry.
	p.plug(mon(1, "DP-1", 0, 0, 100, 100, 1), mon(2, "DP-2", 0, 100, 300, 200, 2))
	b.h.mapped()
	if last := got[len(got)-1]; last.Name != "DP-2" || last.Logical.W != 300 || last.Scale != 2 {
		t.Fatalf("mapped after a move = %+v", last)
	}

	// A window whose monitor left, or of a closed set, reports nothing.
	n := len(got)
	p.plug(mon(1, "DP-1", 0, 0, 100, 100, 1))
	b.h.mapped()
	s.Close()
	a.h.mapped()
	if len(got) != n {
		t.Fatalf("Mapped after removal or Close: %v", got[n:])
	}
}

func TestMappedIsOptional(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1))
	s := newSet(p, Callbacks{})
	if err := s.SetVisible("DP-1", true); err != nil {
		t.Fatal(err)
	}
	p.windows[0].h.mapped()
}

// Keys follow monitor identity: a monitor at the same place under another object is not the
// one that left, and a monitor with no usable geometry has no key.
func TestKeyOfFollowsMonitorIdentity(t *testing.T) {
	p := newFake(t, mon(1, "DP-1", 0, 0, 100, 100, 1), mon(2, "DP-2", 0, 0, 100, 100, 1))
	s := newSet(p, Callbacks{})
	for id, want := range map[uintptr]string{1: "DP-1", 2: "DP-2"} {
		if key, ok := s.keyOf(id); !ok || key != want {
			t.Errorf("keyOf(%d) = %q, %v; want %q", id, key, ok, want)
		}
	}
	if key, ok := s.keyOf(3); ok {
		t.Errorf("keyOf an unknown monitor = %q", key)
	}
	p.plug(mon(3, "DP-1", 0, 0, 100, 100, 1))
	if key, ok := s.keyOf(1); ok {
		t.Errorf("keyOf a monitor that left = %q", key)
	}
	if key, ok := s.keyOf(3); !ok || key != "DP-1" {
		t.Errorf("keyOf the replacement = %q, %v", key, ok)
	}
	s.Close()
	if key, ok := s.keyOf(3); ok {
		t.Errorf("keyOf after Close = %q", key)
	}
}
