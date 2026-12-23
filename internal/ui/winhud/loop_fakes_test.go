package winhud

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
)

// loopSurface is a HUD window: it records what was presented and its visibility.
type loopSurface struct {
	role       surfaceRole
	in         pointerSink
	visible    bool
	through    bool
	presents   int
	x, y, w, h int
	pix        []byte
	destroyed  bool
	registered bool // with the overlay; unregistered once it let go
	released   bool
	presentErr error
	keys       [pageKeys]bool  // paging shortcuts registered
	keyErr     [pageKeys]error // refuses a registration
	unkeyErr   error           // refuses every release
	keyTries   int
	log        *[]string
}

func (s *loopSurface) handle() uintptr { return 1 }

func (s *loopSurface) setVisible(on bool) error {
	if s.destroyed {
		return errors.New("destroyed")
	}
	if on && s.presents == 0 {
		*s.log = append(*s.log, "shown before content")
	}
	s.visible = on
	return nil
}

func (s *loopSurface) setPassThrough(on bool) error { s.through = on; return nil }

func (s *loopSurface) present(c *canvas, x, y int) error {
	if s.presentErr != nil {
		return s.presentErr
	}
	if s.destroyed {
		return errors.New("present on a destroyed window")
	}
	s.presents++
	s.x, s.y, s.w, s.h = x, y, c.w, c.h
	s.pix = append(s.pix[:0], c.pix...)
	return nil
}

// destroy enforces the ownership rule: a window the overlay still holds is never destroyed.
func (s *loopSurface) destroy() error {
	if s.registered && !s.released {
		*s.log = append(*s.log, "destroyed while registered")
	}
	if s.destroyed {
		*s.log = append(*s.log, "destroyed twice")
	}
	s.destroyed, s.in = true, nil
	return nil
}

// loopPlatformFake backs the loop with fake windows, the cells text raster and a recorded timer.
type loopPlatformFake struct {
	ss         []screen
	ssErr      error
	surfaces   []*loopSurface
	surfaceErr error
	texts      []*cells
	closed     int
	timerOn    bool
	timer      time.Duration
	timerSets  int
	clock      uint64
	log        []string
}

func (p *loopPlatformFake) screens() ([]screen, error) { return slices.Clone(p.ss), p.ssErr }

func (p *loopPlatformFake) newSurface(role surfaceRole, in pointerSink) (surfaceOps, error) {
	if p.surfaceErr != nil {
		return nil, p.surfaceErr
	}
	s := &loopSurface{role: role, in: in, log: &p.log}
	p.surfaces = append(p.surfaces, s)
	return s, nil
}

func (p *loopPlatformFake) newText(sc scale) (textRaster, func() error, error) {
	c := &cells{sc: sc, drawn: map[string]int{}}
	p.texts = append(p.texts, c)
	return c, func() error { p.closed++; return nil }, nil
}

func (p *loopPlatformFake) setTimer(d time.Duration) error {
	p.timerOn, p.timer = true, d
	p.timerSets++
	return nil
}

func (p *loopPlatformFake) stopTimer() error { p.timerOn = false; return nil }

func (p *loopPlatformFake) inputClock() uint64 { return p.clock }

// stamp advances the clock and returns the low 32 bits a fresh mouse message carries.
func (p *loopPlatformFake) stamp() uint32 {
	p.clock++
	return uint32(p.clock)
}

// loopOverlayFake applies intended visibility unless a capture guard hides everything, and lets
// tests start and end guards by changing the input generation.
type loopOverlayFake struct {
	refs        []*loopRef
	allowed     bool
	gen         uint64
	hidden      bool
	displays    []display
	show        []bool
	endTurns    int
	next        time.Time
	tickErr     error
	ticks       int
	registerErr error
	release     func() error // the loop's onGuard
	flushes     []chan error // flushes the compositor has not answered
	log         *[]string
}

type loopRef struct {
	o            *loopOverlayFake
	role         surfaceRole
	ops          *loopSurface
	intended     bool
	unregistered bool
}

func (o *loopOverlayFake) register(role surfaceRole, ops surfaceOps) (intent, error) {
	if o.registerErr != nil {
		return nil, o.registerErr
	}
	s := ops.(*loopSurface)
	if s.visible || s.presents > 0 {
		*o.log = append(*o.log, "registered after use")
	}
	s.registered = true
	r := &loopRef{o: o, role: role, ops: s}
	o.refs = append(o.refs, r)
	return r, nil
}

func (r *loopRef) setIntended(v bool) error {
	if r.unregistered {
		return errors.New("unregistered")
	}
	r.intended = v
	return r.ops.setVisible(v && !r.o.hidden)
}

func (r *loopRef) unregister() error {
	if r.ops.destroyed {
		*r.o.log = append(*r.o.log, "unregistered after destruction")
	}
	r.unregistered, r.ops.released = true, true
	return nil
}

func (o *loopOverlayFake) inputAllowed() bool      { return o.allowed }
func (o *loopOverlayFake) inputGeneration() uint64 { return o.gen }
func (o *loopOverlayFake) setDisplays(ds []display) error {
	o.displays = slices.Clone(ds)
	return nil
}
func (o *loopOverlayFake) setShow(on bool) error { o.show = append(o.show, on); return nil }
func (o *loopOverlayFake) endTurn() error        { o.endTurns++; return nil }
func (o *loopOverlayFake) tick(time.Time) (time.Time, error) {
	o.ticks++
	return o.next, o.tickErr
}

// guard starts (true) or ends (false) a guard the way the overlay does: input is refused and
// the generation moves at both edges.
func (o *loopOverlayFake) guard(on bool) {
	o.allowed = !on
	o.gen++
}

// loopCtl records the HUD's controller calls over the scripted fake's.
type loopCtl struct {
	*fake.Controller
	status   core.Status
	settings core.Settings
	answers  []loopAnswer
	cancels  int
	resumes  int
}

type loopAnswer struct {
	id    string
	allow bool
}

func (c *loopCtl) Status() core.Status                { return c.status }
func (c *loopCtl) Settings() core.Settings            { return c.settings }
func (c *loopCtl) Answer(id string, allow bool)       { c.answers = append(c.answers, loopAnswer{id, allow}) }
func (c *loopCtl) Cancel()                            { c.cancels++ }
func (c *loopCtl) Resume()                            { c.resumes++ }
func (c *loopCtl) UpdateSettings(core.Settings) error { return nil }

type loopClock struct{ t time.Time }

func (c *loopClock) now() time.Time          { return c.t }
func (c *loopClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// loopRig is a loop over fakes, on a 1920×1080 primary monitor at 96 DPI with a 40 px taskbar.
type loopRig struct {
	l     *hudLoop
	plat  *loopPlatformFake
	ov    *loopOverlayFake
	ctl   *loopCtl
	clock *loopClock
	fails []error
}

func loopScreen(t testing.TB, dpi int) screen {
	return screen{d: display{Dev: pxRect{0, 0, 1920, 1080}, Sc: mustScale(t, dpi)}, work: pxRect{0, 0, 1920, 1040}}
}

func newLoopRig(t testing.TB, st core.Status) *loopRig {
	t.Helper()
	r := &loopRig{clock: &loopClock{t: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)}}
	r.plat = &loopPlatformFake{ss: []screen{loopScreen(t, 96)}}
	r.ov = &loopOverlayFake{allowed: true, gen: 1, log: &r.plat.log}
	if st.Settings == (core.Settings{}) {
		st.Settings = core.DefaultSettings()
	}
	r.ctl = &loopCtl{Controller: fake.New(), status: st, settings: st.Settings}
	r.l = newHUDLoop(r.plat, r.ov, r.ctl, r.clock.now, func(err error) { r.fails = append(r.fails, err) })
	if err := r.l.start(st); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() {
		if err := r.l.close(); err != nil {
			t.Errorf("close: %v", err)
		}
		if len(r.plat.log) > 0 {
			t.Errorf("window misuse: %v", r.plat.log)
		}
	})
	r.clock.advance(time.Second) // a question on screen from the start is past the allow delay
	return r
}

// event applies events and settles, as one delivery on the UI thread does.
func (r *loopRig) event(evs ...core.Event) {
	for _, ev := range evs {
		r.l.apply(ev)
	}
	r.l.settle()
}

func (r *loopRig) passive() *loopSurface { return r.l.passive.ops.(*loopSurface) }

// button is the window over the live button with action a.
func (r *loopRig) button(t testing.TB, a Action) *target {
	t.Helper()
	for _, tg := range r.l.targets {
		if tg.inUse && tg.t.Action == a {
			return tg
		}
	}
	t.Fatalf("no %v button on screen", a)
	return nil
}

// input sends one fresh mouse message to tg's window, then settles as the thread does after
// a batch of messages.
func (r *loopRig) input(tg *target, k pointerKind, x, y int) {
	tg.ops.(*loopSurface).in(k, x, y, r.plat.stamp())
	r.l.settle()
}

// click presses and releases inside tg's window.
func (r *loopRig) click(tg *target) {
	r.input(tg, pointerDown, 2, 2)
	r.input(tg, pointerUp, 2, 2)
}

func loopWaiting(id string, expires time.Time) core.Status {
	return core.Status{State: core.StateWaiting, Settings: core.DefaultSettings(), Pending: &core.Approval{
		ID: id, StepID: "s-" + id, Title: "Run a command?", Detail: "echo hello", Risk: "Runs on your computer", Expires: expires,
	}}
}

func loopApprovalEvent(st core.Status) core.Event {
	a := *st.Pending
	return core.Event{Kind: core.EvApprovalRequested, Approval: &a}
}

func (r *loopRig) noFailures(t testing.TB) {
	t.Helper()
	if len(r.fails) > 0 {
		t.Fatalf("loop failed: %v", r.fails)
	}
}
