package winhud

import (
	"errors"
	"fmt"
	"sync"
)

var (
	errQueueClosed = errors.New("winhud: the HUD thread has stopped")
	errQueueFull   = errors.New("winhud: the HUD thread is not keeping up")
	errNothing     = errors.New("winhud: nothing to post")
)

// maxQueued bounds the work waiting for the UI thread. Controller events go through the event
// pump, which batches them, so only overlay transitions and a few lifecycle calls queue here: a
// full queue means the thread is stuck, and the caller hears it instead of growing memory.
const maxQueued = 4096

// uiQueue runs functions on the HUD's UI thread in the order they were posted. post never
// blocks and never runs fn itself: it queues fn and wakes the thread, once per batch. Work
// posted before the thread attaches waits for it; after stop every post fails, queued work is
// dropped and done is closed, so a caller waiting for a posted function selects on done.
type uiQueue struct {
	mu      sync.Mutex
	fns     []func()
	spare   []func()
	wake    func() error // nil until the UI thread attaches
	woken   bool         // a wake is outstanding: the thread will drain
	stopped bool
	closed  chan struct{}
	once    sync.Once
}

func newUIQueue() *uiQueue { return &uiQueue{closed: make(chan struct{})} }

// post queues fn for the UI thread. An error means fn will never run.
func (q *uiQueue) post(fn func()) error {
	if fn == nil {
		return errNothing
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped {
		return errQueueClosed
	}
	if len(q.fns) >= maxQueued {
		return errQueueFull
	}
	q.fns = append(q.fns, fn)
	if q.wake == nil || q.woken {
		return nil
	}
	if err := q.wake(); err != nil {
		// Nothing else is queued without a wake in flight: an earlier failed wake removed its
		// own function the same way. Taking fn back keeps "error means never runs".
		q.fns[len(q.fns)-1] = nil
		q.fns = q.fns[:len(q.fns)-1]
		return fmt.Errorf("winhud: wake the HUD thread: %w", err)
	}
	q.woken = true
	return nil
}

// attach connects the UI thread's wake signal and wakes it for anything posted before it ran.
func (q *uiQueue) attach(wake func() error) error {
	if wake == nil {
		return errors.New("winhud: no wake signal")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped {
		return errQueueClosed
	}
	if q.wake != nil {
		return errors.New("winhud: the HUD thread is already attached")
	}
	q.wake = wake
	if len(q.fns) == 0 {
		return nil
	}
	if err := wake(); err != nil {
		return fmt.Errorf("winhud: wake the HUD thread: %w", err)
	}
	q.woken = true
	return nil
}

// drain runs, on the UI thread, everything queued when it started. Work posted meanwhile wakes
// the thread again rather than running in this pass, so the thread's messages are never
// starved. After stop (even from inside a function of this batch) nothing more runs.
func (q *uiQueue) drain() {
	q.mu.Lock()
	fns := q.fns
	q.fns, q.spare = q.spare[:0], nil
	q.woken = false
	q.mu.Unlock()
	for i, fn := range fns {
		fns[i] = nil
		if q.isStopped() {
			clear(fns[i:])
			break
		}
		fn()
	}
	q.mu.Lock()
	if q.spare == nil && !q.stopped {
		q.spare = fns[:0]
	}
	q.mu.Unlock()
}

func (q *uiQueue) isStopped() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.stopped
}

// stop refuses further posts, drops queued work and closes done. It is idempotent.
func (q *uiQueue) stop() {
	q.mu.Lock()
	q.stopped = true
	clear(q.fns)
	q.fns, q.spare, q.wake = nil, nil, nil
	q.mu.Unlock()
	q.once.Do(func() { close(q.closed) })
}

// done is closed once the queue stops: every posted function that has not run never will.
func (q *uiQueue) done() <-chan struct{} { return q.closed }
