// Package capture coordinates hiding every fazai surface before a desktop capture.
package capture

import (
	"context"
	"errors"
	"sync"
)

var (
	// ErrShutdown reports that the coordinator was shut down before or during a capture.
	ErrShutdown = errors.New("capture coordinator is shut down")
	// ErrNilDispatch reports a missing required main-loop dispatcher.
	ErrNilDispatch = errors.New("capture dispatch is required")
	// ErrNilSync reports a missing required compositor roundtrip.
	ErrNilSync = errors.New("capture sync is required")
	// ErrNilSetter reports a missing required surface visibility callback.
	ErrNilSetter = errors.New("capture visibility setter is required")
)

// Dispatch schedules fn on the UI main loop.
type Dispatch func(fn func())

// Sync performs the compositor roundtrip after surfaces are unmapped.
type Sync func()

// Coordinator serializes surface visibility around overlapping captures.
type Coordinator struct {
	dispatch Dispatch
	sync     Sync

	mu       sync.Mutex
	surfaces map[*Surface]*surfaceState
	active   int
	session  *hideSession
	closed   bool
	done     chan struct{}

	// Pointer pass-through lifetime, independent of capture visibility:
	// ptrActive counts PassThrough acquisitions and ptrSession is the
	// current acquisition barrier. See pointer.go.
	ptrActive  int
	ptrSession *ptrBarrier
}

type hideSession struct {
	ready chan struct{}
	once  sync.Once
}

func (s *hideSession) finish() {
	s.once.Do(func() { close(s.ready) })
}

// New constructs a coordinator with a required main-loop dispatcher and compositor roundtrip.
func New(dispatch Dispatch, syncFn Sync) (*Coordinator, error) {
	if dispatch == nil {
		return nil, ErrNilDispatch
	}
	if syncFn == nil {
		return nil, ErrNilSync
	}
	return &Coordinator{
		dispatch: dispatch,
		sync:     syncFn,
		surfaces: make(map[*Surface]*surfaceState),
		done:     make(chan struct{}),
	}, nil
}

// HideForCapture hides all registered surfaces, waits for the shared compositor roundtrip,
// and runs fn inline on the calling goroutine with no coordinator locks held. It must be
// called off the UI main loop. Nested and overlapping calls share one barrier; only the
// last release restores visibility. Cancellation cannot interrupt fn itself, so fn should
// observe ctx when it may block. Cancellation queues restoration without waiting for GTK.
func (c *Coordinator) HideForCapture(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrShutdown
	}
	c.active++
	if c.active == 1 {
		c.session = &hideSession{ready: make(chan struct{})}
	}
	session := c.session
	start := c.active == 1
	c.mu.Unlock()
	defer c.release(ctx)

	if start {
		c.dispatch(func() { c.hide(session) })
	}

	select {
	case <-session.ready:
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return ErrShutdown
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	if c.isClosed() {
		return ErrShutdown
	}

	if fn != nil {
		if err := fn(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.isClosed() {
		return ErrShutdown
	}
	return nil
}

// hide runs on the UI main loop. Display sync is deliberately after the complete unmap batch.
func (c *Coordinator) hide(session *hideSession) {
	c.mu.Lock()
	if c.closed || c.active == 0 || c.session != session {
		c.mu.Unlock()
		session.finish()
		return
	}
	setters := make([]func(bool), 0, len(c.surfaces))
	for _, state := range c.surfaces {
		setters = append(setters, state.setVisible)
	}
	c.mu.Unlock()

	for _, setVisible := range setters {
		setVisible(false)
	}
	c.sync()
	session.finish()
}

// release queues restoration for the last caller. A canceled context or shutdown must not
// strand a caller behind a main loop that has not started or has already stopped.
func (c *Coordinator) release(ctx context.Context) {
	c.mu.Lock()
	if c.active == 0 {
		c.mu.Unlock()
		return
	}
	c.active--
	last := c.active == 0 && !c.closed
	c.mu.Unlock()
	if !last {
		return
	}

	restored := make(chan struct{})
	c.dispatch(func() {
		c.restore()
		close(restored)
	})
	select {
	case <-restored:
	case <-ctx.Done():
	case <-c.done:
	}
}

// restore reads intended visibility at execution time so queued mid-capture changes win.
func (c *Coordinator) restore() {
	c.mu.Lock()
	if c.closed || c.active != 0 {
		c.mu.Unlock()
		return
	}
	type restoration struct {
		setVisible func(bool)
		visible    bool
	}
	restorations := make([]restoration, 0, len(c.surfaces))
	for _, state := range c.surfaces {
		restorations = append(restorations, restoration{state.setVisible, state.intended})
	}
	c.mu.Unlock()

	for _, item := range restorations {
		item.setVisible(item.visible)
	}
}

func (c *Coordinator) isClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

// Close releases capture waiters and prevents further visibility callbacks. It is idempotent.
func (c *Coordinator) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.surfaces = nil
	session := c.session
	close(c.done)
	c.mu.Unlock()
	if session != nil {
		session.finish()
	}
}
