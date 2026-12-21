package winhud

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// guardKind is one of the two protections the overlay gives core: out of every capture, and out
// of the pointer's way. They are independent: each has its own count, session and restoration,
// and a surface is visible only when neither holds it.
type guardKind uint8

const (
	guardCapture guardKind = iota
	guardPointer
	guardKinds
)

func (k guardKind) String() string {
	if k == guardPointer {
		return "pointer"
	}
	return "capture"
}

const (
	// maxFlushRounds bounds the apply, flush and recheck rounds one acquisition may take when
	// surfaces keep changing under it.
	maxFlushRounds = 3
	// restoreRetry is how soon tick asks to run again while a restoration is still owed.
	restoreRetry = 250 * time.Millisecond
)

var (
	// errOverlayClosed reports a guard refused or cut short because the overlay closed.
	errOverlayClosed = errors.New("winhud: overlay is closed")
	// errOverlayStopped reports a guard cut short because the UI loop stopped.
	errOverlayStopped = errors.New("winhud: overlay UI loop stopped")
	// errGuardSuperseded finishes a pass whose session was already released; nobody waits on
	// it, so it never reaches a caller.
	errGuardSuperseded = errors.New("winhud: guard pass superseded")
	// errGuardUnsettled reports surfaces that kept changing through every flush round.
	errGuardUnsettled = errors.New("winhud: surfaces kept changing during a guard")
	// errRestoreRetry tags a restoration tick retried and will retry again; it reaches the
	// loop inside an overlayWarning.
	errRestoreRetry = errors.New("winhud: restoration still owed")
)

// barrier is one acquisition or restoration, finished exactly once with its result. Its fields
// are guarded by the overlay's mutex; closing ready is the happens-before edge for err.
type barrier struct {
	ready    chan struct{}
	err      error
	finished bool
	// posted is set once the acquisition is queued: a session never queued changed nothing
	// and needs no restoration.
	posted bool
}

func newBarrier() *barrier { return &barrier{ready: make(chan struct{})} }

// finishLocked settles b with err the first time only. The caller holds o.mu.
func (b *barrier) finishLocked(err error) {
	if b.finished {
		return
	}
	b.err, b.finished = err, true
	close(b.ready)
}

// guardState is one kind's shared lifetime: how many callers hold it, the acquisition they
// share, and whether a restoration is still owed. Guarded by the overlay's mutex.
type guardState struct {
	active  int
	session *barrier
	// owed is set by the last release of a queued session and cleared by a restoration that
	// succeeded; while set, tick retries the restoration, so a failed post or apply never
	// leaves fazai hidden or unclickable for good.
	owed bool
}

// guard runs fn once every fazai surface is protected for k, on the calling goroutine with no
// overlay lock held. Nested and concurrent callers share one acquisition: a UI pass applies the
// holds, then the compositor is flushed off the UI thread and a second UI pass rechecks the
// surfaces, repeating if they changed. fn never runs when protection was not confirmed: a failed
// post, exclusion, hide, pass-through or flush, cancellation, shutdown or close. The last caller
// out queues the restoration and waits for it, bounded by ctx and shutdown, so its failure
// reaches the caller.
//
// After fn succeeded, PassThrough keeps the success (the input was delivered) even when the
// restoration wait is cut short, while HideForCapture reports a cancellation, stop or close
// found after fn or during that wait, as the Linux capture coordinator does.
func (o *overlay) guard(ctx context.Context, k guardKind, fn func() error) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	o.mu.Lock()
	if o.closed {
		o.mu.Unlock()
		return errOverlayClosed
	}
	g := &o.guards[k]
	g.active++
	start := g.active == 1
	if start {
		g.session = newBarrier()
		// A press that began before the guard must not complete after it.
		o.inputGen++
	}
	s := g.session
	o.mu.Unlock()

	// Deferred so even a panicking fn releases its hold. A release failure joins an earlier
	// one instead of replacing it.
	performed := false
	defer func() {
		relErr := o.release(ctx, k, performed && k == guardPointer)
		switch {
		case relErr == nil:
		case retErr == nil:
			retErr = relErr
		case !errors.Is(retErr, relErr):
			retErr = errors.Join(retErr, relErr)
		}
	}()

	if start {
		err := o.d.Post(func() { o.acquire(k, s) })
		o.mu.Lock()
		if err != nil {
			s.finishLocked(fmt.Errorf("winhud: queue %s guard: %w", k, err))
		} else {
			s.posted = true
		}
		o.mu.Unlock()
	}

	select {
	case <-s.ready:
		retErr = s.err
	case <-ctx.Done():
		retErr = ctx.Err()
	case <-o.d.Done:
		retErr = errOverlayStopped
	case <-o.closing:
		retErr = errOverlayClosed
	}
	if retErr == nil {
		retErr = o.stillRunning(ctx)
	}
	if retErr == nil && fn != nil {
		retErr = fn()
		performed = retErr == nil
	}
	if retErr == nil && k == guardCapture {
		// As the Linux coordinator: a capture taken while the caller was cancelled or fazai
		// was shutting down is not reported as a success, nested or not.
		retErr = o.stillRunning(ctx)
	}
	return retErr
}

// stillRunning reports why a guard must not go on: cancellation, the loop stopping or close.
func (o *overlay) stillRunning(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-o.d.Done:
		return errOverlayStopped
	case <-o.closing:
		return errOverlayClosed
	default:
		return nil
	}
}

// release drops one hold on k. The last one queues one restoration and waits for it; see guard
// for what an interrupted wait returns. A session whose acquisition was never queued changed
// nothing and is not restored. The count drops before the post, so a new acquisition can
// interleave: the restoration rereads the count on the UI thread and never restores over a
// newer session. A restoration that cannot be queued stays owed and tick retries it.
func (o *overlay) release(ctx context.Context, k guardKind, preserveSuccess bool) error {
	o.mu.Lock()
	g := &o.guards[k]
	if g.active == 0 {
		o.mu.Unlock()
		return nil
	}
	g.active--
	last := g.active == 0 && !o.closed
	posted := false
	if last {
		posted = g.session.posted
		g.session = nil
		o.inputGen++
		if posted {
			g.owed = true
		}
	}
	o.mu.Unlock()
	if !posted {
		return nil
	}

	rb := newBarrier()
	if err := o.d.Post(func() { o.restore(k, rb) }); err != nil {
		return fmt.Errorf("winhud: queue %s restoration, left to the next tick: %w", k, err)
	}
	select {
	case <-rb.ready:
		return rb.err
	case <-ctx.Done():
	case <-o.d.Done:
	case <-o.closing:
	}
	// The wait was cut short: a pass that still settled in time reports its result unchanged.
	select {
	case <-rb.ready:
		return rb.err
	default:
	}
	if preserveSuccess {
		return nil
	}
	return o.stillRunning(ctx)
}

// current reports whether s is still k's live session, finishing it when it is not. UI thread.
func (o *overlay) current(k guardKind, s *barrier) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case o.closed:
		s.finishLocked(errOverlayClosed)
		return false
	case o.guards[k].session != s:
		s.finishLocked(errGuardSuperseded)
		return false
	}
	return true
}

func (o *overlay) finish(s *barrier, err error) {
	o.mu.Lock()
	s.finishLocked(err)
	o.mu.Unlock()
}

// acquire runs on the UI thread for session s: it applies k's holds to every surface, then
// hands the changes to the compositor through flushAndRecheck. A pass for a released session
// applies nothing.
func (o *overlay) acquire(k guardKind, s *barrier) {
	if !o.current(k, s) {
		return
	}
	if err := o.releaseForGuard(); err != nil {
		o.finish(s, err)
		return
	}
	o.held[k] = true
	if o.menu != nil {
		o.menu.hold(k, true)
	}
	var err error
	if k == guardCapture {
		err = o.suppressCapture()
	} else {
		err = o.suppressPointer()
	}
	if err != nil {
		o.finish(s, err)
		return
	}
	o.flushAndRecheck(k, s, 1)
}

// flushAndRecheck waits off the UI thread for the tray menu to close and then for the
// compositor, and queues a recheck pass that finishes s once nothing changed meanwhile. Waiters
// are bounded by their ctx, the loop and close; a stale completion only settles a barrier nobody
// waits on.
func (o *overlay) flushAndRecheck(k guardKind, s *barrier, round int) {
	menu := o.menu
	go func() {
		if menu != nil {
			if err := menu.awaitClosed(); err != nil {
				o.finish(s, fmt.Errorf("winhud: close the tray menu before %s guard: %w", k, err))
				return
			}
		}
		if err := o.d.Platform.flush(); err != nil {
			o.finish(s, fmt.Errorf("winhud: flush before %s guard: %w", k, err))
			return
		}
		if err := o.d.Post(func() { o.recheck(k, s, round) }); err != nil {
			o.finish(s, fmt.Errorf("winhud: queue %s guard recheck: %w", k, err))
		}
	}()
}

// recheck runs on the UI thread after a flush. It enforces k's holds again on the surfaces as
// they are now: one that came up, lost its exclusion or its transparency since the last pass
// is hidden and the compositor flushed once more, up to maxFlushRounds. Otherwise s succeeds.
func (o *overlay) recheck(k guardKind, s *barrier, round int) {
	if !o.current(k, s) {
		return
	}
	changed, err := o.enforce(k)
	switch {
	case err != nil:
		o.finish(s, err)
	case !changed:
		o.finish(s, nil)
	case round >= maxFlushRounds:
		o.finish(s, errGuardUnsettled)
	default:
		o.flushAndRecheck(k, s, round+1)
	}
}

// restore runs on the UI thread for the last release of k. A pass that finds k held again
// belongs to a released session and leaves the newer one alone; surfaces otherwise go back to
// their latest intent. A failure leaves the restoration owed for tick to retry.
func (o *overlay) restore(k guardKind, rb *barrier) {
	o.mu.Lock()
	if o.closed || o.guards[k].active > 0 {
		rb.finishLocked(nil)
		o.mu.Unlock()
		return
	}
	o.mu.Unlock()
	err := o.unhold(k)
	o.mu.Lock()
	if err == nil {
		o.guards[k].owed = false
	}
	rb.finishLocked(err)
	o.mu.Unlock()
}

// retryOwed reruns restorations still owed while their guard is free. UI thread, from tick.
func (o *overlay) retryOwed() (owed bool, err error) {
	var errs []error
	for k := range guardKinds {
		o.mu.Lock()
		due := !o.closed && o.guards[k].owed && o.guards[k].active == 0
		o.mu.Unlock()
		if !due {
			continue
		}
		uerr := o.unhold(k)
		o.mu.Lock()
		if uerr == nil && o.guards[k].active == 0 {
			o.guards[k].owed = false
		}
		owed = owed || o.guards[k].owed
		o.mu.Unlock()
		if uerr != nil {
			errs = append(errs, overlayWarning{fmt.Errorf("%w: retry %s restoration: %w", errRestoreRetry, k, uerr)})
		}
	}
	return owed, errors.Join(errs...)
}

// unhold lifts k's holds from every surface and brings each back to its latest intent.
func (o *overlay) unhold(k guardKind) error {
	o.held[k] = false
	if o.menu != nil {
		o.menu.hold(k, false)
	}
	o.mu.Lock()
	o.inputGen++
	o.mu.Unlock()
	var errs []error
	for _, s := range o.surfaces {
		if k == guardCapture {
			s.capHold = false
		} else {
			if s.ptrSet && s.role == roleInteractive {
				if err := s.ops.setPassThrough(false); err != nil {
					errs = append(errs, fmt.Errorf("winhud: restore input to a surface: %w", err))
					continue // still transparent: its pass-through stays recorded for the retry
				}
			}
			s.ptrSet, s.ptrHold = false, false
		}
		if err := s.apply(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// suppressCapture keeps every surface out of the picture. When each one's exclusion from
// capture is confirmed now, visible surfaces stay up and only hidden ones are held hidden;
// otherwise every surface hides.
func (o *overlay) suppressCapture() error {
	excluded := true
	for _, s := range o.surfaces {
		s.excluded = o.d.Platform.exclude(s.ops.handle()) == nil
		excluded = excluded && s.excluded
	}
	o.hideAll = !excluded
	var errs []error
	for _, s := range o.surfaces {
		s.capHold = o.hideAll || !s.shownNow()
		if err := s.apply(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// suppressPointer makes every surface ignore the pointer across processes: confirmed input
// transparency, or hidden when that fails.
func (o *overlay) suppressPointer() error {
	var errs []error
	for _, s := range o.surfaces {
		if err := s.passThrough(); err != nil {
			s.ptrHold = true
		}
		if err := s.apply(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// enforce rechecks every surface on screen against k's hold. changed reports a hide, which
// needs another flush.
func (o *overlay) enforce(k guardKind) (changed bool, err error) {
	if k == guardCapture {
		return o.enforceCapture()
	}
	var errs []error
	for _, s := range o.surfaces {
		if !s.shownNow() || s.passThrough() == nil {
			continue
		}
		s.ptrHold = true
		changed = true
		if aerr := s.apply(); aerr != nil {
			errs = append(errs, aerr)
		}
	}
	return changed, errors.Join(errs...)
}

// enforceCapture confirms the exclusion of every surface on screen. One that lost it makes
// the capture fall back to hiding everything, as when exclusion was incomplete from the start.
func (o *overlay) enforceCapture() (changed bool, err error) {
	lost := o.hideAll
	for _, s := range o.surfaces {
		if lost {
			break
		}
		if s.shownNow() && o.d.Platform.exclude(s.ops.handle()) != nil {
			s.excluded, lost = false, true
		}
	}
	if !lost {
		return false, nil
	}
	o.hideAll = true
	var errs []error
	for _, s := range o.surfaces {
		changed = changed || s.shownNow()
		s.capHold = true
		if aerr := s.apply(); aerr != nil {
			errs = append(errs, aerr)
		}
	}
	return changed, errors.Join(errs...)
}
