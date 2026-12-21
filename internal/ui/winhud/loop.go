package winhud

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// pointerKind is what a HUD window reports of the mouse.
type pointerKind uint8

const (
	pointerMove pointerKind = iota
	pointerDown
	pointerUp
	pointerLeave
)

// pointerSink receives an interactive window's mouse input on the UI thread, in device pixels
// of the window's client area, with the input clock reading of when the input happened.
type pointerSink func(k pointerKind, x, y int, at uint32)

// loopPlatform is what the loop needs from the OS, all on the UI thread. The Win32 side backs
// it with hidden layered windows, GDI text, one thread timer and the message clock; tests use
// fakes.
type loopPlatform interface {
	// screens lists the monitors, the HUD's among them.
	screens() ([]screen, error)
	// newSurface makes a hidden window; in receives an interactive window's mouse input.
	newSurface(role surfaceRole, in pointerSink) (surfaceOps, error)
	// newText makes fonts for a DPI, with the function that frees them.
	newText(sc scale) (textRaster, func() error, error)
	// setTimer arms the one timer to fire once after d, replacing an armed one.
	setTimer(d time.Duration) error
	stopTimer() error
	// inputClock is the 64-bit uptime in milliseconds; input stamps are its low 32 bits.
	inputClock() uint64
}

// loopOverlay is the part of the overlay the loop drives, on the UI thread.
type loopOverlay interface {
	register(role surfaceRole, ops surfaceOps) (intent, error)
	inputAllowed() bool
	inputGeneration() uint64
	setDisplays(ds []display) error
	setShow(on bool) error
	// onGuard sets what must succeed before a guard may run its callback.
	onGuard(release func() error)
	// onScreen reports ref's surface visible with no guard; flushed answers once the compositor
	// presented what was drawn so far.
	onScreen(ref intent) bool
	flushed() <-chan error
	endTurn() error
	tick(now time.Time) (time.Time, error)
}

// intent is a registered surface: the loop states whether it should be visible and the overlay
// decides when it is, around captures and pointer guards.
type intent interface {
	setIntended(visible bool) error
	unregister() error
}

// minTimer keeps a deadline already due from turning the timer into a busy loop.
const minTimer = 15 * time.Millisecond

// hudSurface is one of the loop's windows and its registration.
type hudSurface struct {
	ops      surfaceOps
	ref      intent
	intended bool
}

// target is an interactive window over one button of the capsule: the window at index i of
// l.targets shows button i of the prepared frame, at rest (l.cuts[i]) or hovered (the
// painter's tile i), so it is opaque and takes clicks from any process while the capsule under
// it lets clicks through. A window is reused for later buttons; since is when it was last
// bound, and input stamped before that was meant for an earlier binding.
type target struct {
	hudSurface
	index   int
	t       Target
	at      pxRect // the button in capsule device pixels
	since   uint64
	inUse   bool
	hovered bool // its window shows the hover tile
}

// pressState is a press waiting for its release: the button it landed on, the window it
// landed in, the overlay's input generation and the conversation and turn on screen then. A
// guard in between voids it, and a click never acts on a later turn than the one pressed.
type pressState struct {
	t    Target
	tg   *target
	gen  uint64
	conv string
	turn int
	ok   bool
}

// hudLoop is the HUD's state on the UI thread: the model, what is on screen and the timer.
// Window procedures only record input; the loop acts on it in settle, after each batch of
// work, where it also prepares, paints and presents a changed frame and rearms the timer once.
// It never waits for the overlay.
type hudLoop struct {
	plat loopPlatform
	ov   loopOverlay
	ctl  core.Controller
	now  func() time.Time
	fail func(error)

	model    *hudmodel.Model
	settings hudSettings
	// trayChanged hears the state and Yolo mode on screen whenever they change; nil without a
	// tray.
	trayChanged func(tray.Snapshot)
	traySeen    tray.Snapshot

	scr       screen
	sc        scale
	bounds    Bounds
	closeText func() error
	painter   *painter

	passive *hudSurface
	targets []*target
	frame   *Frame   // the frame on screen; nil when hidden
	ox, oy  int      // the capsule's device origin on screen
	rest    canvas   // the frame at rest, as the capsule window shows it
	cuts    []canvas // each button at rest, cut from rest

	hover      *target // the button shown hovered
	wantHover  *target // the button the pointer is over, recorded by the window procedure
	press      pressState
	click      pressState // a completed click, acted on in settle
	gen        uint64     // the overlay generation hover and press belong to
	inputSince uint64     // input stamped before this predates the last guard edge
	pages      pagingInput

	dirty, placeDirty, displaysDirty bool

	armed, fired time.Time
	lastWarn     string // the last recoverable overlay failure logged
	inside       bool   // a loop method is running: a reentrant pointer event is dropped
	closed       bool
}

func newHUDLoop(plat loopPlatform, ov loopOverlay, ctl core.Controller, now func() time.Time, fail func(error)) *hudLoop {
	if now == nil {
		now = time.Now
	}
	return &hudLoop{plat: plat, ov: ov, ctl: ctl, now: now, fail: fail}
}

// start seeds the HUD from st, which the caller read after subscribing so no event falls
// between them, makes and registers the capsule's window and shows the first frame.
func (l *hudLoop) start(st core.Status) error {
	l.model = hudmodel.New(st, l.ctl, l.now)
	l.settings = settingsOf(st.Settings)
	if err := l.ov.setShow(l.settings.overlay); err != nil {
		return fmt.Errorf("winhud: overlay setting: %w", err)
	}
	s, err := l.newSurface(rolePassive, l.pageInput)
	if err != nil {
		return err
	}
	l.passive = s
	l.startPages()
	l.gen, l.inputSince = l.ov.inputGeneration(), l.plat.inputClock()
	l.displaysDirty, l.dirty = true, true
	return l.step()
}

// newSurface makes a window and registers it before it can ever be shown.
func (l *hudLoop) newSurface(role surfaceRole, in pointerSink) (*hudSurface, error) {
	ops, err := l.plat.newSurface(role, in)
	if err != nil {
		return nil, fmt.Errorf("winhud: create HUD window: %w", err)
	}
	ref, err := l.ov.register(role, ops)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("winhud: register HUD window: %w", err), ops.destroy())
	}
	return &hudSurface{ops: ops, ref: ref}, nil
}

// apply reduces one controller event.
func (l *hudLoop) apply(ev core.Event) {
	if l.closed {
		return
	}
	if ev.Kind == core.EvSettings {
		l.applySettings(l.ctl.Settings())
	}
	l.model.Apply(ev)
	if turnEnds(ev) {
		if err := l.ov.endTurn(); err != nil {
			l.fail(fmt.Errorf("winhud: end the overlay's turn: %w", err))
		}
	}
	l.dirty = true
}

// applySettings shows what changed in s: the Yolo marker, the overlay and the edge.
func (l *hudLoop) applySettings(s core.Settings) {
	next := settingsOf(s)
	if next.yolo != l.settings.yolo {
		l.model.SetYolo(next.yolo)
		l.dirty = true
	}
	if next.overlay != l.settings.overlay {
		if err := l.ov.setShow(next.overlay); err != nil {
			l.fail(fmt.Errorf("winhud: overlay setting: %w", err))
		}
	}
	if next.edge != l.settings.edge {
		l.placeDirty, l.dirty = true, true
	}
	l.settings = next
}

// displaysChanged is called by any HUD window when monitors, their DPI or work areas change.
func (l *hudLoop) displaysChanged() { l.displaysDirty = true }

// timer is the armed deadline arriving.
func (l *hudLoop) timer() {
	if l.closed {
		return
	}
	l.fired, l.armed = l.armed, time.Time{}
	if l.model.Tick() {
		l.dirty = true
	}
}

// settle runs after every batch of work on the UI thread. A failure stops the HUD.
func (l *hudLoop) settle() {
	if l.closed {
		return
	}
	if err := l.step(); err != nil {
		l.fail(err)
	}
}

// step voids input across a guard, acts on a completed click, reloads monitors, puts a changed
// frame on screen and rearms the timer.
func (l *hudLoop) step() error {
	l.inside = true
	defer func() { l.inside = false }()
	l.syncTray()
	l.checkGuard()
	l.collectPage()
	l.runClick()
	l.runPageTurn()
	if l.displaysDirty {
		l.displaysDirty = false
		if err := l.reloadDisplays(); err != nil {
			return err
		}
	}
	if l.dirty || l.placeDirty {
		if err := l.syncCapsule(); err != nil {
			return err
		}
	}
	if err := l.syncHover(); err != nil {
		return err
	}
	l.syncPages()
	return l.rearm()
}

// syncTray tells the tray what the HUD now shows, before anything is redrawn, so a menu
// offering an older state is void first.
func (l *hudLoop) syncTray() {
	if l.trayChanged == nil {
		return
	}
	now := tray.Snapshot{State: l.model.View().State, Yolo: l.settings.yolo}
	if now != l.traySeen {
		l.traySeen = now
		l.trayChanged(now)
	}
}

// reloadDisplays reads the monitors, tells the overlay, and remakes the fonts when the HUD's
// monitor has another DPI.
func (l *hudLoop) reloadDisplays() error {
	ss, err := l.plat.screens()
	if err != nil {
		return fmt.Errorf("winhud: list monitors: %w", err)
	}
	scr, err := hudScreen(ss)
	if err != nil {
		return err
	}
	if err := l.ov.setDisplays(displaysOf(ss)); err != nil {
		return fmt.Errorf("winhud: overlay monitors: %w", err)
	}
	if l.painter == nil || scr.d.Sc != l.sc {
		text, closeText, err := l.plat.newText(scr.d.Sc)
		if err != nil {
			return fmt.Errorf("winhud: HUD fonts: %w", err)
		}
		p, err := newPainter(text)
		if err != nil {
			return errors.Join(err, closeText())
		}
		old := l.closeText
		l.closeText, l.painter, l.sc = closeText, p, scr.d.Sc
		if old != nil {
			if err := old(); err != nil {
				return fmt.Errorf("winhud: free the old HUD fonts: %w", err)
			}
		}
	}
	l.scr, l.bounds = scr, l.sc.boundsIn(scr.work)
	l.placeDirty, l.dirty = true, true
	return nil
}

// rearm points the timer at the earliest of the model's and the overlay's deadlines. Each
// deadline that fired and is due is dropped before they are compared, so one a source keeps
// can neither spin the timer nor hide the other's later deadline; one the timer reached early
// is armed for the rest of its wait.
func (l *hudLoop) rearm() error {
	now := l.now()
	live := func(d time.Time) time.Time {
		if !d.IsZero() && d.Equal(l.fired) && !now.Before(d) {
			return time.Time{}
		}
		return d
	}
	var next time.Time
	if v := l.model.View(); v.HasDeadline {
		next = live(v.NextDeadline)
	}
	on, err := l.ov.tick(now)
	if err != nil {
		if !tickRecoverable(err) {
			return fmt.Errorf("winhud: overlay animation: %w", err)
		}
		// A warning (a drawing dropped as too large, a restoration retried at the deadline it
		// returned): the HUD and its Yolo marker keep going. Logged once per
		// distinct failure, since the same one may come back on every settle.
		if msg := err.Error(); msg != l.lastWarn {
			l.lastWarn = msg
			slog.Warn("winhud: overlay", "err", err)
		}
	} else {
		l.lastWarn = ""
	}
	if on = live(on); !on.IsZero() && (next.IsZero() || on.Before(next)) {
		next = on
	}
	if next.Equal(l.armed) {
		return nil
	}
	if next.IsZero() {
		l.armed = time.Time{}
		if err := l.plat.stopTimer(); err != nil {
			return fmt.Errorf("winhud: stop the HUD timer: %w", err)
		}
		return nil
	}
	d := max(next.Sub(now), minTimer)
	if err := l.plat.setTimer(d); err != nil {
		l.armed = time.Time{}
		return fmt.Errorf("winhud: arm the HUD timer: %w", err)
	}
	l.armed = next
	return nil
}

// tickRecoverable reports an overlay tick failure the HUD survives: one the overlay marked
// as a warning (overlayWarning) where it happened, such as a drawing too large to show or a
// restoration it retries at the deadline it returned. A wrap is what it wraps, and a group
// (errors.Join or a multi-%w wrapper) is recoverable only when every member is, so a hard
// failure beside a warning stays fatal. Anything unmarked is fatal.
func tickRecoverable(err error) bool {
	switch e := err.(type) {
	case nil:
		return false
	case overlayWarning:
		return true
	case interface{ Unwrap() []error }:
		errs := e.Unwrap()
		for _, m := range errs {
			if !tickRecoverable(m) {
				return false
			}
		}
		return len(errs) > 0
	}
	return tickRecoverable(errors.Unwrap(err))
}

// close unregisters and destroys every window of the loop and frees the fonts. The overlay
// is closed by the caller afterwards. It is idempotent.
func (l *hudLoop) close() error {
	if l.closed {
		return nil
	}
	l.closed = true
	var errs []error
	if !l.armed.IsZero() {
		errs = append(errs, l.plat.stopTimer())
	}
	errs = append(errs, l.closePages())
	for _, tg := range l.targets {
		errs = append(errs, tg.release())
	}
	if l.passive != nil {
		errs = append(errs, l.passive.release())
	}
	l.targets, l.passive, l.hover, l.wantHover, l.frame = nil, nil, nil, nil, nil
	l.press, l.click = pressState{}, pressState{}
	if l.closeText != nil {
		errs = append(errs, l.closeText())
	}
	l.closeText, l.painter = nil, nil
	return errors.Join(errs...)
}

// release unregisters the surface and then destroys its window.
func (s *hudSurface) release() error {
	return errors.Join(s.ref.unregister(), s.ops.destroy())
}

// want states the surface's intended visibility when it changes.
func (s *hudSurface) want(on bool) error {
	if s.intended == on {
		return nil
	}
	if err := s.ref.setIntended(on); err != nil {
		return fmt.Errorf("winhud: HUD window visibility: %w", err)
	}
	s.intended = on
	return nil
}
