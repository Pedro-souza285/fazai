package capture

import (
	"context"
	"errors"
)

// PointerHandler is one surface's pass-through participant. The coordinator
// invokes it on the UI main thread: ignore asks for an empty input region,
// !ignore restores the surface's normal region. The participant must call
// done exactly once when the change is confirmed by the compositor, or with
// the failure reason. done is safe to call from any goroutine, late, and
// after the surface is torn down. A participant with no mapped surface may
// complete immediately; a surface that maps or remaps must consult
// PointerSuppressed so no presented frame is clickable.
type PointerHandler func(ignore bool, done func(error))

// ptrBarrier is the acknowledgment barrier of one suppress or restore pass.
// Its fields are guarded by the coordinator's mutex; closing ready is the
// happens-before edge for err.
type ptrBarrier struct {
	ready    chan struct{}
	pending  int
	finished bool
	err      error
	// batch is true while the dispatched enrollment pass has not run yet.
	// The pass holds one pending reservation until then, so no acknowledgment
	// can finish the barrier before every registered participant is enrolled,
	// and registrations in that window wait for the batch instead of pushing.
	batch bool
}

func newPtrBarrier() *ptrBarrier {
	return &ptrBarrier{ready: make(chan struct{})}
}

// finishLocked closes the barrier at most once. The caller must hold c.mu.
func (b *ptrBarrier) finishLocked() {
	if b.finished {
		return
	}
	b.finished = true
	close(b.ready)
}

// ptrSlot is one in-flight apply. done consumes it exactly once, however
// late or often it is called.
type ptrSlot struct {
	barrier  *ptrBarrier // nil for a push nobody waits on
	consumed bool
}

// PassThrough empties the input region of every registered participant,
// waits for all of them to acknowledge, runs fn on the calling goroutine
// with no coordinator lock held, and restores regions when the last caller
// releases. The restore pass reaches every participant that was pushed,
// even one whose confirmation failed, since its region may have been
// applied before the failure was reported. Concurrent and nested calls
// share one suppression session. PassThrough returns the acquisition or
// restoration failure. Cancellation or shutdown before fn runs returns
// ctx.Err or ErrShutdown. Once fn ran and returned nil, that performed
// success is preserved: a later cancellation or shutdown only bounds the
// restore wait and is not itself returned, though a restoration failure
// that settled in time still propagates. Suppression is independent of the
// visibility suppression done by HideForCapture and needs no compositor
// roundtrip: every changed mapped surface acknowledges individually. It
// must be called off the UI main loop; fn should observe ctx when it may
// block.
func (c *Coordinator) PassThrough(ctx context.Context, fn func() error) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrShutdown
	}
	c.ptrActive++
	if c.ptrActive == 1 {
		c.ptrSession = newPtrBarrier()
		c.ptrSession.batch = true
		c.ptrSession.pending = 1 // the batch reservation, released at enrollment
	}
	session := c.ptrSession
	start := c.ptrActive == 1
	c.mu.Unlock()

	// The release is deferred so even a panicking fn cannot wedge the
	// coordinator. Its failure joins any earlier one instead of being
	// swallowed, unless it is already represented.
	performed := false
	defer func() {
		relErr := c.releasePointer(ctx, performed)
		switch {
		case relErr == nil:
		case retErr == nil:
			retErr = relErr
		case !errors.Is(retErr, relErr):
			retErr = errors.Join(retErr, relErr)
		}
	}()

	if start {
		c.dispatch(func() { c.suppressPass(session) })
	}

	select {
	case <-session.ready:
		if session.err != nil {
			retErr = session.err
		}
	case <-ctx.Done():
		retErr = ctx.Err()
	case <-c.done:
		retErr = ErrShutdown
	}

	if retErr == nil {
		if err := ctx.Err(); err != nil {
			retErr = err
		} else if c.isClosed() {
			retErr = ErrShutdown
		}
	}
	if retErr == nil && fn != nil {
		if err := fn(); err != nil {
			retErr = err
		} else {
			performed = true
		}
	}
	if retErr == nil && !performed {
		if err := ctx.Err(); err != nil {
			retErr = err
		} else if c.isClosed() {
			retErr = ErrShutdown
		}
	}
	return retErr
}

// suppressPass runs on the UI main loop: it re-reads the session at execution
// time so a pass queued for a superseded or canceled session applies nothing,
// and pushes the suppress intent to every registered participant. Handlers
// are invoked with no lock held.
func (c *Coordinator) suppressPass(session *ptrBarrier) {
	c.mu.Lock()
	if c.closed || c.ptrActive == 0 || c.ptrSession != session {
		session.finishLocked()
		c.mu.Unlock()
		return
	}
	type push struct {
		handler PointerHandler
		done    func(error)
	}
	var pushes []push
	for _, state := range c.surfaces {
		if state.pointer == nil {
			continue
		}
		state.ptrPushed = true
		handler, done := c.pushLocked(state, session)
		pushes = append(pushes, push{handler, done})
	}
	session.batch = false
	session.pending-- // release the dispatch reservation
	if session.pending == 0 {
		session.finishLocked()
	}
	c.mu.Unlock()

	for _, p := range pushes {
		p.handler(true, p.done)
	}
}

// releasePointer drops one acquisition. The last release queues one restore
// pass and waits for its acknowledgments, bounded by ctx and shutdown, so a
// restoration failure can propagate to the caller. When preserveSuccess is
// true the interruption itself is not an error after the wait was cut short,
// but a barrier failure that already settled still wins unchanged. The
// decrement happens before the dispatch under no lock, so a new acquisition
// can interleave: the restore pass re-reads the intent at execution time and
// never applies over a newer suppression.
func (c *Coordinator) releasePointer(ctx context.Context, preserveSuccess bool) error {
	c.mu.Lock()
	if c.ptrActive == 0 {
		c.mu.Unlock()
		return nil
	}
	c.ptrActive--
	last := c.ptrActive == 0 && !c.closed
	if last {
		c.ptrSession = nil
	}
	c.mu.Unlock()
	if !last {
		return nil
	}

	rs := newPtrBarrier()
	c.dispatch(func() { c.restorePass(rs) })
	select {
	case <-rs.ready:
		return rs.err
	case <-ctx.Done():
	case <-c.done:
	}
	// The wait was cut short: a barrier that still settled in time reports
	// its failure unchanged. Otherwise a performed success keeps its result;
	// without one, the interruption itself is the result.
	select {
	case <-rs.ready:
		return rs.err
	default:
	}
	if preserveSuccess {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.isClosed() {
		return ErrShutdown
	}
	return nil
}

// restorePass runs on the UI main loop. A pass that finds suppression active
// again belongs to a released session and must not apply over the newer one.
func (c *Coordinator) restorePass(rs *ptrBarrier) {
	c.mu.Lock()
	if c.closed || c.ptrActive > 0 {
		rs.finishLocked()
		c.mu.Unlock()
		return
	}
	type push struct {
		handler PointerHandler
		done    func(error)
	}
	var pushes []push
	for _, state := range c.surfaces {
		if state.pointer == nil || !state.ptrPushed {
			continue
		}
		// The participant was pushed even if its confirmation failed: its
		// region may have been applied before the failure was reported.
		state.ptrPushed = false
		handler, done := c.pushLocked(state, rs)
		pushes = append(pushes, push{handler, done})
	}
	if rs.pending == 0 {
		rs.finishLocked()
	}
	c.mu.Unlock()

	for _, p := range pushes {
		p.handler(false, p.done)
	}
}

// pushLocked records one in-flight apply against the surface state and,
// while the barrier is open, counts it there. The returned done consumes
// the slot exactly once from any goroutine. The caller must hold c.mu and
// must invoke the handler only after releasing it.
func (c *Coordinator) pushLocked(state *surfaceState, barrier *ptrBarrier) (PointerHandler, func(error)) {
	slot := &ptrSlot{}
	if barrier != nil && !barrier.finished {
		slot.barrier = barrier
		barrier.pending++
	}
	state.ptrSlots = append(state.ptrSlots, slot)
	handler := state.pointer
	return handler, func(err error) {
		c.mu.Lock()
		c.consumeSlotLocked(state, slot, err)
		c.mu.Unlock()
	}
}

// consumeSlotLocked settles a slot exactly once. The first real failure a
// barrier hears is its result; consuming for a teardown is not a failure.
// The caller must hold c.mu.
func (c *Coordinator) consumeSlotLocked(state *surfaceState, slot *ptrSlot, err error) {
	if slot.consumed {
		return
	}
	slot.consumed = true
	for i, pending := range state.ptrSlots {
		if pending == slot {
			state.ptrSlots = append(state.ptrSlots[:i], state.ptrSlots[i+1:]...)
			break
		}
	}
	barrier := slot.barrier
	if barrier == nil {
		return
	}
	if err != nil && barrier.err == nil {
		barrier.err = err
	}
	barrier.pending--
	if barrier.pending == 0 {
		barrier.finishLocked()
	}
}

// SetPointerHandler registers, replaces or removes (nil) the surface's
// pass-through participant. It runs on the UI main thread; removal is
// idempotent. Replacing or removing the handler retires the surface's
// outstanding applies: the new participant is authoritative, so stale dones
// are inert and stale failures cannot poison a session. When suppression
// is in effect a fresh handler receives the suppress intent — individually
// before SetPointerHandler returns once the enrollment batch ran, or
// deferred to the batch itself while the batch is still outstanding. In
// that window nothing is invoked for the surface and PointerSuppressed
// stays false until the batch push lands, so a canceled batch cannot
// strand it in an empty region. Either way a participant joining
// mid-capture cannot stay clickable, and while the session barrier is
// still open the join extends it.
func (s *Surface) SetPointerHandler(h PointerHandler) error {
	if s == nil || s.coordinator == nil {
		return nil
	}
	c := s.coordinator
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrShutdown
	}
	state, ok := c.surfaces[s]
	if !ok {
		c.mu.Unlock()
		return nil // unregistered surfaces are inert, like SetVisible
	}
	retire := append([]*ptrSlot(nil), state.ptrSlots...)
	state.pointer = h
	var done func(error)
	join := h != nil && c.ptrActive > 0 && !c.ptrSession.batch
	if join {
		state.ptrPushed = true
		handler, d := c.pushLocked(state, c.ptrSession)
		h, done = handler, d
	}
	for _, slot := range retire {
		c.consumeSlotLocked(state, slot, nil)
	}
	c.mu.Unlock()

	if join {
		h(true, done)
	}
	return nil
}

// PointerSuppressed reports this surface's own suppression state: true only
// from an actual suppression push by the enrollment batch or a join until
// the matching restore push. Before enrollment it is false even while a
// session is acquiring — a surface that maps or remaps in that window comes
// up normal and the batch itself covers it — and it is false again once the
// restore was pushed, after the handler is removed, after unregister and
// after Close. Reading it can never strand a surface in an empty region
// behind a canceled or superseded batch.
func (s *Surface) PointerSuppressed() bool {
	if s == nil || s.coordinator == nil {
		return false
	}
	c := s.coordinator
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	state, ok := c.surfaces[s]
	return ok && state.pointer != nil && state.ptrPushed
}
