package takeover

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// The Windows watcher's portable half: what a low-level hook message means and how one watcher
// run starts, reports and stops. It has no build tag so it is tested on every platform against a
// fake hookBackend; hook_windows.go supplies the real hooks.
//
// Windows marks input that SendInput produced (fazai's own included) with an injected flag. Such
// input is never the human: the same rule as virtual uinput devices on Linux. A remote-control
// tool that injects input is therefore not seen either.

// Win32 values the classification uses (winuser.h).
const (
	wmKeyDown     = 0x0100
	wmKeyUp       = 0x0101
	wmSysKeyDown  = 0x0104
	wmSysKeyUp    = 0x0105
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmMouseHWheel = 0x020E

	llkhfLowerILInjected = 0x02
	llkhfInjected        = 0x10
	llkhfUp              = 0x80
	llmhfInjected        = 0x01
	llmhfLowerILInjected = 0x02

	vkEscape = 0x1B
)

const (
	hookHeartbeat    = 200 * time.Millisecond
	hookCoalesce     = 25 * time.Millisecond
	hookStartTimeout = 2 * time.Second
	hookStopTimeout  = 2 * time.Second
	hookStopRetry    = 50 * time.Millisecond
	// hookPulse is how often the hook thread's message loop proves it is turning; hookStall
	// without one means the hooks may no longer be serviced and health must not read healthy.
	hookPulse = 100 * time.Millisecond
	hookStall = time.Second
	hookQueue = 256
)

var (
	// errHooksBusy means another watcher in this process still owns the hooks (or is still
	// stopping): the callbacks are process-wide, so only one run may deliver at a time.
	errHooksBusy = errors.New("takeover: another watcher is running or still stopping")
	// errHooksStopTimeout means the hook thread did not exit in time; the hooks stay owned until
	// it does, so a later run is refused rather than doubled.
	errHooksStopTimeout = errors.New("takeover: the input hooks didn't stop in time")
)

// hookSink receives the hook callbacks' messages and queues human input for the run loop. key
// and mouse run only on the hook thread, one message at a time, so their state needs no lock.
type hookSink struct {
	now    func() time.Time
	events chan Event
	// escape holds an Escape that found events full: cancelling must never be lost.
	escape chan Event
	// pulse is signalled by the hook thread's message loop each time it turns.
	pulse chan struct{}

	down        [256]bool // physical keys held, so auto-repeat adds nothing (as on Linux)
	lastPointer time.Time
	lastWheel   time.Time
}

func newHookSink(now func() time.Time) *hookSink {
	return &hookSink{now: now, events: make(chan Event, hookQueue), escape: make(chan Event, 1), pulse: make(chan struct{}, 1)}
}

// loopAlive is called by the hook thread's message loop on every message it takes, timer
// ticks included. It never blocks.
func (s *hookSink) loopAlive() {
	select {
	case s.pulse <- struct{}{}:
	default:
	}
}

// key handles one WH_KEYBOARD_LL message.
func (s *hookSink) key(wParam uintptr, vk, flags uint32) {
	if flags&(llkhfInjected|llkhfLowerILInjected) != 0 {
		return
	}
	tracked := vk < uint32(len(s.down))
	if flags&llkhfUp != 0 || wParam == wmKeyUp || wParam == wmSysKeyUp {
		if tracked {
			s.down[vk] = false
		}
		return
	}
	if wParam != wmKeyDown && wParam != wmSysKeyDown {
		return
	}
	if tracked {
		if s.down[vk] {
			return // auto-repeat: the first press already signalled takeover
		}
		s.down[vk] = true
	}
	if vk == vkEscape {
		s.send(Escape)
		return
	}
	s.send(Key)
}

// mouse handles one WH_MOUSE_LL message. Button releases add nothing.
func (s *hookSink) mouse(wParam uintptr, flags uint32) {
	if flags&(llmhfInjected|llmhfLowerILInjected) != 0 {
		return
	}
	switch wParam {
	case wmMouseMove:
		s.coalesced(&s.lastPointer, Pointer)
	case wmLButtonDown, wmRButtonDown, wmMButtonDown, wmXButtonDown:
		s.send(Click)
	case wmMouseWheel, wmMouseHWheel:
		s.coalesced(&s.lastWheel, Wheel)
	}
}

func (s *hookSink) coalesced(last *time.Time, k Kind) {
	now := s.now()
	if !last.IsZero() && now.Sub(*last) < hookCoalesce {
		return
	}
	*last = now
	s.sendAt(k, now)
}

func (s *hookSink) send(k Kind) { s.sendAt(k, s.now()) }

// sendAt never blocks: Windows silently removes a hook that is slow to return, so a full queue
// loses an event rather than the hook. Any one event pauses, so losing the rest costs nothing;
// an Escape falls back to its own slot.
func (s *hookSink) sendAt(k Kind, at time.Time) {
	ev := Event{Kind: k, At: at}
	select {
	case s.events <- ev:
		return
	default:
	}
	if k == Escape {
		select {
		case s.escape <- ev:
		default: // an Escape is already pending
		}
	}
}

// hookBackend installs the native hooks. start returns at once; the session says when the hooks
// are in.
type hookBackend interface {
	start(sink *hookSink) hookSession
}

// hookSession is one hook thread.
type hookSession interface {
	// ready yields one value: nil once both hooks are installed, else why not (whatever was
	// installed already released).
	ready() <-chan error
	// stop asks the thread to unhook and exit. It may be called before ready and more than once.
	stop() error
	// done is closed after the thread has released its hooks and exited.
	done() <-chan struct{}
	// err is why the thread ended (nil after a clean requested stop); valid once done is closed.
	err() error
}

// activeHooks is the sink the process-wide hook callbacks deliver to; nil while no run owns them.
var activeHooks atomic.Pointer[hookSink]

// hookRunner is the Windows watcher's lifecycle, over any backend.
type hookRunner struct {
	backend      hookBackend
	now          func() time.Time
	startTimeout time.Duration
	stopTimeout  time.Duration
	stopRetry    time.Duration
	heartbeat    time.Duration
	stall        time.Duration
}

func newHookRunner(b hookBackend) hookRunner {
	return hookRunner{
		backend:      b,
		now:          time.Now,
		startTimeout: hookStartTimeout,
		stopTimeout:  hookStopTimeout,
		stopRetry:    hookStopRetry,
		heartbeat:    hookHeartbeat,
		stall:        hookStall,
	}
}

// run installs the hooks, forwards human input to emit and reports health on start and every
// heartbeat until ctx ends or the hook thread dies. The hooks are released on every way out; if
// the thread outlives stopTimeout the hooks stay owned until it exits and run says so.
func (h hookRunner) run(ctx context.Context, emit func(Event), report func(Health)) error {
	sink := newHookSink(h.now)
	if !activeHooks.CompareAndSwap(nil, sink) {
		report(Health{Fault: errHooksBusy.Error()})
		return errHooksBusy
	}
	sess := h.backend.start(sink)

	start := time.NewTimer(h.startTimeout)
	defer start.Stop()
	select {
	case err := <-sess.ready():
		if err != nil {
			stopErr := h.release(sess, sink)
			fault := "takeover: " + err.Error()
			report(Health{Fault: fault})
			return errors.Join(fmt.Errorf("takeover: %w", err), stopErr)
		}
	case <-ctx.Done():
		return cancelled(ctx, h.release(sess, sink))
	case <-start.C:
		stopErr := h.release(sess, sink)
		const fault = "takeover: the input hooks didn't start in time"
		report(Health{Fault: fault})
		return errors.Join(errors.New(fault), stopErr)
	}

	healthy := Health{Alive: true, Keyboard: true, Pointer: true}
	report(healthy)
	lastPulse := h.now()
	beat := time.NewTicker(h.heartbeat)
	defer beat.Stop()
	for {
		// An Escape that overflowed the queue goes out before anything else is waited on.
		select {
		case ev := <-sink.escape:
			emit(ev)
		default:
		}
		select {
		case <-ctx.Done():
			return cancelled(ctx, h.release(sess, sink))
		case <-sess.done():
			// The thread is gone, so release only hands the hooks back; its result is sess.err(),
			// already part of the error below.
			_ = h.release(sess, sink)
			err := errors.New("takeover: the input hook thread stopped")
			if cause := sess.err(); cause != nil {
				err = fmt.Errorf("takeover: the input hook thread stopped: %w", cause)
			}
			report(Health{Fault: err.Error()})
			return err
		case ev := <-sink.escape:
			emit(ev)
		case ev := <-sink.events:
			emit(ev)
		case <-sink.pulse:
			lastPulse = h.now()
		case <-beat.C:
			// A pulse already queued counts: the loop turned even if this select saw the tick first.
			select {
			case <-sink.pulse:
				lastPulse = h.now()
			default:
			}
			if h.now().Sub(lastPulse) > h.stall {
				const fault = "takeover: the input hooks stopped responding"
				report(Health{Fault: fault})
				return errors.Join(errors.New(fault), h.release(sess, sink))
			}
			report(healthy)
		}
	}
}

// cancelled is a run's result when ctx ended it: ctx's error itself when the hooks came off
// cleanly, so callers comparing against context.Canceled keep working; otherwise both, so a
// cleanup failure is never mistaken for a clean stop.
func cancelled(ctx context.Context, stopErr error) error {
	if stopErr == nil {
		return ctx.Err()
	}
	return errors.Join(ctx.Err(), stopErr)
}

// release stops the session and waits, bounded, for its thread to exit, asking again while the
// request fails, and returns whatever went wrong taking the hooks off (sess.err()). Ownership of
// the hooks passes back only once the thread is gone; on timeout a watcher hands it back
// whenever the thread does exit, and until then new runs are refused.
func (h hookRunner) release(sess hookSession, sink *hookSink) error {
	giveBack := func() { activeHooks.CompareAndSwap(sink, nil) }
	stopErr := sess.stop()
	deadline := time.NewTimer(h.stopTimeout)
	defer deadline.Stop()
	retry := time.NewTicker(h.stopRetry)
	defer retry.Stop()
	for {
		select {
		case <-sess.done():
			giveBack()
			return sess.err()
		case <-retry.C:
			if stopErr != nil {
				stopErr = sess.stop()
			}
		case <-deadline.C:
			go func() {
				<-sess.done()
				giveBack()
			}()
			if stopErr != nil {
				return errors.Join(errHooksStopTimeout, stopErr)
			}
			return errHooksStopTimeout
		}
	}
}

// hookAPI is the native calls one hook thread makes to set up, so the order and the release of a
// partial setup are tested without Windows.
type hookAPI interface {
	installKeyboard() (uintptr, error)
	installMouse() (uintptr, error)
	uninstall(name string, h uintptr) error
	startPulse() (uintptr, error)
	stopPulse(id uintptr) error
}

// installHooks installs the keyboard hook, the mouse hook and the pulse timer, in that order.
// On failure whatever was installed is released before it returns; on success release undoes
// everything in reverse order and reports every failure.
func installHooks(api hookAPI) (release func() error, err error) {
	var undo []func() error
	releaseAll := func() error {
		var errs []error
		for i := len(undo) - 1; i >= 0; i-- {
			errs = append(errs, undo[i]())
		}
		undo = nil
		return errors.Join(errs...)
	}
	fail := func(err error) (func() error, error) {
		return nil, errors.Join(err, releaseAll())
	}
	kh, err := api.installKeyboard()
	if err != nil {
		return fail(fmt.Errorf("install keyboard hook: %w", err))
	}
	undo = append(undo, func() error { return api.uninstall("keyboard", kh) })
	mh, err := api.installMouse()
	if err != nil {
		return fail(fmt.Errorf("install mouse hook: %w", err))
	}
	undo = append(undo, func() error { return api.uninstall("mouse", mh) })
	timer, err := api.startPulse()
	if err != nil {
		return fail(fmt.Errorf("start the hook pulse timer: %w", err))
	}
	undo = append(undo, func() error { return api.stopPulse(timer) })
	return releaseAll, nil
}
