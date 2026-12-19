package canvas

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/ui/capture"
)

// fakeSurface behaves like a GTK window: showing realizes it once and maps it, hiding
// unmaps it, each firing the window's handlers synchronously. Like a wl_surface, the input
// region survives unmap and remap; only a new surface (unrealize) starts without one.
type fakeSurface struct {
	t        *testing.T
	w        *canvasWindow
	shown    bool
	realized bool
	// clears counts clearInput calls while realized; cleared says the current surface has
	// the empty input region; maps counts maps without it.
	clears    int
	cleared   bool
	openMaps  int
	ticks     map[int]func(int64)
	nextTick  int
	draws     int
	destroyed bool
}

func (s *fakeSurface) alive(call string) {
	s.t.Helper()
	if s.destroyed {
		s.t.Fatalf("%s on a destroyed surface", call)
	}
}

func (s *fakeSurface) setMapped(on bool) {
	s.alive("setMapped")
	if on == s.shown {
		return
	}
	s.shown = on
	if on {
		if !s.realized {
			s.realized = true
			s.cleared = false // a new GdkSurface accepts input everywhere
			s.w.onRealize()
		}
		if !s.cleared {
			s.openMaps++
		}
		s.w.onMap()
		return
	}
	s.w.onUnmap()
}

// unrealize drops the hidden window's surface, as GTK does when it is unrealized.
func (s *fakeSurface) unrealize() {
	if s.shown {
		s.t.Fatal("unrealize while shown")
	}
	s.realized, s.cleared = false, false
}

func (s *fakeSurface) visible() bool { return s.shown }

func (s *fakeSurface) clearInput() {
	s.alive("clearInput")
	if s.realized {
		s.clears++
		s.cleared = true
	}
}

func (s *fakeSurface) addTick(fn func(int64)) func() {
	s.alive("addTick")
	if s.ticks == nil {
		s.ticks = make(map[int]func(int64))
	}
	s.nextTick++
	id := s.nextTick
	s.ticks[id] = fn
	return func() { delete(s.ticks, id) }
}

func (s *fakeSurface) queueDraw() { s.alive("queueDraw"); s.draws++ }

func (s *fakeSurface) destroy() {
	s.alive("destroy")
	s.destroyed = true
}

// frame runs every installed tick once.
func (s *fakeSurface) frame(micros int64) {
	for _, fn := range s.ticks {
		fn(micros)
	}
}

// waitBudget bounds every wait on the fake main loop or a capture goroutine.
const waitBudget = 5 * time.Second

// mainLoop is a manual capture dispatcher: queued functions run when the test pumps.
type mainLoop struct {
	t  *testing.T
	mu sync.Mutex
	q  []func()
}

func (l *mainLoop) dispatch(fn func()) {
	l.mu.Lock()
	l.q = append(l.q, fn)
	l.mu.Unlock()
}

// pump runs queued functions, and those they queue, until none is left. A queue that
// never drains fails the test.
func (l *mainLoop) pump() {
	l.t.Helper()
	for range 1000 {
		l.mu.Lock()
		q := l.q
		l.q = nil
		l.mu.Unlock()
		if len(q) == 0 {
			return
		}
		for _, fn := range q {
			fn()
		}
	}
	l.t.Fatal("the main loop queue never drained")
}

// until pumps until done reports true, within waitBudget.
func (l *mainLoop) until(what string, done func() bool) {
	l.t.Helper()
	deadline := time.Now().Add(waitBudget)
	for {
		l.pump()
		if done() {
			return
		}
		if time.Now().After(deadline) {
			l.t.Fatalf("%s: not within %v", what, waitBudget)
		}
		time.Sleep(time.Millisecond)
	}
}

type windowTest struct {
	t     *testing.T
	loop  *mainLoop
	coord *capture.Coordinator
	s     *fakeSurface
	w     *canvasWindow
	ticks []int64
	maps  int
}

func newWindowTest(t *testing.T) *windowTest {
	t.Helper()
	wt := &windowTest{t: t, loop: &mainLoop{t: t}}
	coord, err := capture.New(wt.loop.dispatch, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(coord.Close)
	wt.coord = coord
	wt.s = &fakeSurface{t: t}
	w, err := newCanvasWindow(wt.s, coord, hooks{
		tick:   func(us int64) { wt.ticks = append(wt.ticks, us) },
		mapped: func() { wt.maps++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	wt.s.w = w
	wt.w = w
	return wt
}

func (wt *windowTest) show(on bool) {
	wt.w.setVisible(on)
	wt.loop.pump()
}

// hold starts a capture and returns once every surface is hidden; release ends it. The
// capture runs under the test's context and is let go at cleanup, so a failing test never
// leaves its goroutine behind.
func (wt *windowTest) hold() (release func()) {
	wt.t.Helper()
	entered, done, exit := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	var once sync.Once
	finish := func() { once.Do(func() { close(done) }) }
	wt.t.Cleanup(finish)
	ctx := wt.t.Context()
	go func() {
		exit <- wt.coord.HideForCapture(ctx, func() error {
			close(entered)
			select {
			case <-done:
			case <-ctx.Done():
			}
			return nil
		})
	}()
	wt.loop.until("capture start", func() bool { return closed(entered) })
	return func() {
		wt.t.Helper()
		finish()
		var err error
		wt.loop.until("capture end", func() bool {
			select {
			case err = <-exit:
				return true
			default:
				return false
			}
		})
		if err != nil {
			wt.t.Fatal(err)
		}
		wt.loop.pump()
	}
}

func closed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestWindowStartsHiddenAndRegistered(t *testing.T) {
	wt := newWindowTest(t)
	wt.loop.pump()
	if wt.s.shown || wt.s.realized {
		t.Fatal("a new window mapped before it was shown")
	}
	// Registered: a capture with the window shown hides it.
	wt.show(true)
	release := wt.hold()
	if wt.s.shown {
		t.Fatal("the window stayed mapped during a capture")
	}
	release()
	if !wt.s.shown {
		t.Fatal("the window was not restored after the capture")
	}
}

func TestWindowRegistrationFailureLeavesNothing(t *testing.T) {
	loop := &mainLoop{t: t}
	coord, err := capture.New(loop.dispatch, func() {})
	if err != nil {
		t.Fatal(err)
	}
	coord.Close()
	s := &fakeSurface{t: t}
	w, err := newCanvasWindow(s, coord, hooks{})
	if !errors.Is(err, capture.ErrShutdown) || w != nil {
		t.Fatalf("newCanvasWindow = %v, %v; want nil, ErrShutdown", w, err)
	}
	if !s.destroyed {
		t.Fatal("the surface outlived the failed registration")
	}
}

func TestWindowShownDuringCaptureWaitsForRelease(t *testing.T) {
	wt := newWindowTest(t)
	release := wt.hold()
	wt.show(true)
	if wt.s.shown {
		t.Fatal("a canvas mapped in the middle of a capture")
	}
	release()
	if !wt.s.shown {
		t.Fatal("the canvas wanted during the capture did not map after it")
	}
}

// The empty input region is set once per surface, before its first map, and never again
// while the surface lives: a repeated set makes GDK commit a frame it does not paint.
func TestWindowSetsInputOncePerSurface(t *testing.T) {
	wt := newWindowTest(t)
	check := func(when string, clears int) {
		t.Helper()
		if wt.s.openMaps != 0 || !wt.s.cleared || wt.s.clears != clears {
			t.Fatalf("%s: %d maps without the region, cleared %v in %d calls; want 0, true, %d",
				when, wt.s.openMaps, wt.s.cleared, wt.s.clears, clears)
		}
	}
	wt.show(true)
	check("first map", 1)
	wt.show(false)
	wt.show(true)
	check("remap", 1)
	release := wt.hold()
	release()
	if !wt.s.shown {
		t.Fatal("not restored after a capture")
	}
	check("after a capture", 1)
	wt.show(false)
	wt.s.unrealize()
	wt.show(true)
	check("a new surface", 2)
}

func TestWindowTicksOnlyWhileMappedAndTicking(t *testing.T) {
	wt := newWindowTest(t)
	wt.w.setTicking(true)
	if len(wt.s.ticks) != 0 {
		t.Fatal("a hidden canvas has a tick callback")
	}
	wt.show(true)
	wt.s.frame(1)
	if len(wt.s.ticks) != 1 || len(wt.ticks) != 1 {
		t.Fatalf("mapped and ticking: %d callbacks, %d ticks; want 1 and 1", len(wt.s.ticks), len(wt.ticks))
	}
	release := wt.hold()
	if len(wt.s.ticks) != 0 {
		t.Fatal("a canvas hidden for a capture keeps its tick callback")
	}
	release()
	wt.s.frame(2)
	if len(wt.s.ticks) != 1 || len(wt.ticks) != 2 {
		t.Fatalf("after remap: %d callbacks, %d ticks; want 1 and 2", len(wt.s.ticks), len(wt.ticks))
	}
	wt.w.setTicking(true) // idempotent
	if len(wt.s.ticks) != 1 {
		t.Fatalf("%d callbacks after ticking twice, want 1", len(wt.s.ticks))
	}
	wt.w.setTicking(false)
	wt.s.frame(3)
	if len(wt.s.ticks) != 0 || len(wt.ticks) != 2 {
		t.Fatalf("ticking off: %d callbacks, %d ticks; want 0 and 2", len(wt.s.ticks), len(wt.ticks))
	}
}

func TestWindowDestroy(t *testing.T) {
	wt := newWindowTest(t)
	wt.w.setTicking(true)
	wt.show(true)
	wt.w.destroy()
	wt.w.destroy()
	if !wt.s.destroyed || len(wt.s.ticks) != 0 {
		t.Fatalf("destroyed %v, %d tick callbacks", wt.s.destroyed, len(wt.s.ticks))
	}
	// Unregistered: a later capture and every late call leave the dead surface alone
	// (fakeSurface fails the test on any call after destroy).
	release := wt.hold()
	release()
	wt.w.setVisible(true)
	wt.w.setTicking(true)
	wt.w.queueDraw()
	wt.w.apply(true)
	wt.w.onRealize()
	wt.w.onMap()
	wt.loop.pump()
}

func TestWindowQueueDraw(t *testing.T) {
	wt := newWindowTest(t)
	wt.w.queueDraw()
	if wt.s.draws != 1 {
		t.Fatalf("draws %d, want 1", wt.s.draws)
	}
}

// Every map is reported, the restore after each capture included, because every map stacks
// the canvas above the HUD; a hide, and anything after destroy, is not.
func TestWindowReportsEveryMap(t *testing.T) {
	wt := newWindowTest(t)
	check := func(when string, want int) {
		t.Helper()
		if wt.maps != want {
			t.Fatalf("%s: %d maps reported, want %d", when, wt.maps, want)
		}
	}
	wt.show(true)
	check("first show", 1)
	wt.show(true)
	check("shown again while mapped", 1)
	for i := range 3 {
		release := wt.hold()
		check("hidden for a capture", 1+i)
		release()
		check("restored after a capture", 2+i)
	}
	wt.show(false)
	check("hidden", 4)
	wt.show(true)
	check("shown again", 5)
	wt.w.destroy()
	wt.w.onMap()
	check("map after destroy", 5)
}
