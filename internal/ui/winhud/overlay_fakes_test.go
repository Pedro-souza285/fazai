package winhud

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// The overlay's fakes. The test goroutine is the UI thread: it registers surfaces, pumps the
// fake loop's queue and reads every fake's state. Guards run on their own goroutines, as core
// calls them, and touch only the overlay's locked state.

const testWait = 5 * time.Second

// fakeLoop is a UI queue the test drains by hand, so every interleaving is chosen.
type fakeLoop struct {
	mu      sync.Mutex
	q       []func()
	postErr error
	done    chan struct{}
}

func newFakeLoop() *fakeLoop { return &fakeLoop{done: make(chan struct{})} }

func (l *fakeLoop) post(fn func()) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.postErr != nil {
		return l.postErr
	}
	l.q = append(l.q, fn)
	return nil
}

func (l *fakeLoop) failPosts(err error) {
	l.mu.Lock()
	l.postErr = err
	l.mu.Unlock()
}

func (l *fakeLoop) queued() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.q)
}

// pump runs every queued call, including ones queued meanwhile, on the calling goroutine.
func (l *fakeLoop) pump() int {
	n := 0
	for {
		l.mu.Lock()
		if len(l.q) == 0 {
			l.mu.Unlock()
			return n
		}
		fn := l.q[0]
		l.q = l.q[1:]
		l.mu.Unlock()
		fn()
		n++
	}
}

// waitQueued waits until at least n calls are queued.
func (l *fakeLoop) waitQueued(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for l.queued() < n {
		if time.Now().After(deadline) {
			t.Fatalf("queue holds %d calls, want %d", l.queued(), n)
		}
		time.Sleep(time.Millisecond)
	}
}

// fakeSurface is a window that records what it was asked and can be told to fail.
type fakeSurface struct {
	h                                    uintptr
	visible, pass                        bool
	visErr, passErr, presErr, destroyErr error
	log                                  []string
	presents                             int
	x, y                                 int
	frame                                canvas
	destroyed                            int
}

func (s *fakeSurface) handle() uintptr { return s.h }

func (s *fakeSurface) setVisible(on bool) error {
	s.log = append(s.log, fmt.Sprintf("visible %v", on))
	if s.visErr != nil {
		return s.visErr
	}
	s.visible = on
	return nil
}

func (s *fakeSurface) setPassThrough(on bool) error {
	s.log = append(s.log, fmt.Sprintf("pass %v", on))
	if s.passErr != nil {
		return s.passErr
	}
	s.pass = on
	return nil
}

func (s *fakeSurface) present(c *canvas, x, y int) error {
	s.log = append(s.log, "present")
	if s.presErr != nil {
		return s.presErr
	}
	s.presents++
	s.x, s.y = x, y
	s.frame.pix = append(s.frame.pix[:0], c.pix...)
	s.frame.w, s.frame.h = c.w, c.h
	return nil
}

func (s *fakeSurface) destroy() error {
	s.destroyed++
	return s.destroyErr
}

// fakePlatform records exclusions and flushes. The guards flush off the UI thread, so its state
// is locked; gate, when set, holds every flush until a value arrives.
type fakePlatform struct {
	mu          sync.Mutex
	failExclude map[uintptr]error
	excludes    int
	flushErr    error
	flushes     int
	gate        chan struct{}
}

func (p *fakePlatform) exclude(h uintptr) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.excludes++
	return p.failExclude[h]
}

func (p *fakePlatform) flush() error {
	p.mu.Lock()
	gate := p.gate
	p.mu.Unlock()
	if gate != nil {
		// Bounded so a test that fails while a flush waits does not leak it.
		select {
		case <-gate:
		case <-time.After(testWait):
			return errors.New("test never opened the flush gate")
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.flushes++
	return p.flushErr
}

func (p *fakePlatform) failExcluding(h uintptr, err error) {
	p.mu.Lock()
	p.failExclude[h] = err
	p.mu.Unlock()
}

func (p *fakePlatform) failFlush(err error) {
	p.mu.Lock()
	p.flushErr = err
	p.mu.Unlock()
}

func (p *fakePlatform) setGate(g chan struct{}) {
	p.mu.Lock()
	p.gate = g
	p.mu.Unlock()
}

func (p *fakePlatform) counts() (excludes, flushes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.excludes, p.flushes
}

// fakeClock is a settable clock, safe from any goroutine.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// testRig is an overlay with every dependency faked.
type testRig struct {
	o        *overlay
	loop     *fakeLoop
	plat     *fakePlatform
	clock    *fakeClock
	passives []*fakeSurface
	passErr  error
	texts    int
	textsOff int
	cells    *cells // the last font set made
	nextH    uintptr
}

func newRig(t *testing.T) *testRig {
	t.Helper()
	r := &testRig{
		loop:  newFakeLoop(),
		plat:  &fakePlatform{failExclude: map[uintptr]error{}},
		clock: &fakeClock{t: time.Unix(1_700_000_000, 0)},
		nextH: 100,
	}
	o, err := newOverlay(overlayDeps{
		Post: r.loop.post,
		Done: r.loop.done,
		NewPassive: func() (surfaceOps, error) {
			if r.passErr != nil {
				return nil, r.passErr
			}
			s := r.surface()
			r.passives = append(r.passives, s)
			return s, nil
		},
		Platform: r.plat,
		NewText: func(sc scale) (textRaster, func() error, error) {
			r.texts++
			r.cells = newCells(t, sc.dpi)
			return r.cells, func() error { r.textsOff++; return nil }, nil
		},
		Now: r.clock.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.o = o
	return r
}

// surface makes a fake window with a fresh handle.
func (r *testRig) surface() *fakeSurface {
	r.nextH++
	return &fakeSurface{h: r.nextH}
}

// shown registers a fake surface of role and asks for it on screen.
func (r *testRig) shown(t *testing.T, role surfaceRole) (*fakeSurface, *surfaceRef) {
	t.Helper()
	s := r.surface()
	ref, err := r.o.register(role, s)
	if err != nil {
		t.Fatal(err)
	}
	if err := ref.setIntended(true); err != nil {
		t.Fatal(err)
	}
	return s, ref
}

// guardRun is one guard call on its own goroutine with an fn the test holds open.
type guardRun struct {
	entered chan struct{}
	proceed chan struct{}
	result  chan error
	ran     atomic.Bool
}

func startGuard(o *overlay, ctx context.Context, k guardKind, fnErr error) *guardRun {
	g := &guardRun{entered: make(chan struct{}, 1), proceed: make(chan struct{}), result: make(chan error, 1)}
	fn := func() error {
		g.ran.Store(true)
		g.entered <- struct{}{}
		select {
		case <-g.proceed:
			return fnErr
		case <-time.After(testWait):
			return errors.New("test never let fn return")
		}
	}
	go func() {
		if k == guardCapture {
			g.result <- o.HideForCapture(ctx, fn)
		} else {
			g.result <- o.PassThrough(ctx, fn)
		}
	}()
	return g
}

// enter pumps the loop until fn starts: acquisition, the off-thread flush and the recheck.
func (g *guardRun) enter(t *testing.T, l *fakeLoop) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		l.pump()
		select {
		case <-g.entered:
			return
		case err := <-g.result:
			t.Fatalf("guard returned %v before fn ran", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("fn did not run")
		}
		time.Sleep(time.Millisecond)
	}
}

// finish lets fn return and waits for the guard's result, pumping restorations meanwhile.
func (g *guardRun) finish(t *testing.T, l *fakeLoop) error {
	t.Helper()
	close(g.proceed)
	return g.wait(t, l)
}

// wait pumps the loop until the guard returns.
func (g *guardRun) wait(t *testing.T, l *fakeLoop) error {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		l.pump()
		select {
		case err := <-g.result:
			return err
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("guard did not return")
		}
		time.Sleep(time.Millisecond)
	}
}

// send hands a value to a gated flush, failing instead of blocking when none waits.
func send(t *testing.T, gate chan<- struct{}) {
	t.Helper()
	select {
	case gate <- struct{}{}:
	case <-time.After(testWait):
		t.Fatal("no flush waited at the gate")
	}
}

// onlyWarnings classifies err as the loop does: through joins, every leaf must be an
// overlayWarning for the error to be soft.
func onlyWarnings(err error) bool {
	if err == nil {
		return false
	}
	if _, ok := err.(overlayWarning); ok {
		return true
	}
	j, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return false
	}
	for _, e := range j.Unwrap() {
		if !onlyWarnings(e) {
			return false
		}
	}
	return true
}

// recvErr waits for a guard's result without pumping the loop.
func recvErr(t *testing.T, ch <-chan error) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(testWait):
		t.Fatal("guard did not return")
		return nil
	}
}

// display1 is an 800×600 monitor at device origin (x, y) and dpi.
func display1(t *testing.T, name string, x, y, dpi int) display {
	t.Helper()
	return display{
		Out: desktop.Output{Name: name, Logical: desktop.Rect{X: float64(x), Y: float64(y), W: 800, H: 600}, Scale: 1},
		Dev: pxRect{x, y, x + 800, y + 600},
		Sc:  mustScale(t, dpi),
	}
}

var errFake = errors.New("fake failure")
