package capture

// Behavioral tests for pointer pass-through coordination (phase 2 M1b).
// Proposed API under test:
//
//	type PointerHandler func(ignore bool, done func(error))
//	func (s *Surface) SetPointerHandler(h PointerHandler) error
//	func (s *Surface) PointerSuppressed() bool
//	func (c *Coordinator) PassThrough(ctx context.Context, fn func() error) error
//
// Contract exercised here: one dispatched suppress pass and one dispatched
// restore pass per session on the UI main thread; each apply carries a done
// the participant calls exactly once; fn runs only after every participant
// acknowledges; the restore pass reaches every participant that was pushed,
// even one whose confirmation failed; the last release waits for restore
// acknowledgments; concurrent and nested callers share one session; stale
// or late dones are consumed without mutating state; unregistration
// resolves outstanding applies; suppression is independent of
// HideForCapture visibility.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func startPass(c *Coordinator, ctx context.Context, fn func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- c.PassThrough(ctx, fn) }()
	return result
}

func receivePass(t *testing.T, result <-chan error) error {
	t.Helper()
	return receiveWithin(t, result, "PassThrough")
}

func receiveWithin[T any](t *testing.T, ch <-chan T, description string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", description)
		var zero T
		return zero
	}
}

// fakePointer is a pass-through participant whose applies the test
// acknowledges explicitly, one by one.
type fakePointer struct {
	mu      sync.Mutex
	applies []bool
	dones   []func(error)
}

func (p *fakePointer) handler(ignore bool, done func(error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.applies = append(p.applies, ignore)
	p.dones = append(p.dones, done)
}

func (p *fakePointer) applied() []bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]bool(nil), p.applies...)
}

// complete resolves the apply at index i once.
func (p *fakePointer) complete(t *testing.T, i int, err error) {
	t.Helper()
	p.mu.Lock()
	if i >= len(p.dones) {
		p.mu.Unlock()
		t.Fatalf("no apply %d, have %d", i, len(p.dones))
	}
	done := p.dones[i]
	p.mu.Unlock()
	done(err)
}

func setPointer(t *testing.T, s *Surface, h PointerHandler) {
	t.Helper()
	if err := s.SetPointerHandler(h); err != nil {
		t.Fatalf("SetPointerHandler: %v", err)
	}
}

func waitApplies(t *testing.T, p *fakePointer, n int) {
	t.Helper()
	deadline := time.Now().Add(testTimeout)
	for len(p.applied()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %d applies, have %v", n, p.applied())
		}
		time.Sleep(time.Millisecond)
	}
}

func wantApplies(t *testing.T, p *fakePointer, want []bool) {
	t.Helper()
	if got := p.applied(); !slices.Equal(got, want) {
		t.Fatalf("applies = %v, want %v", got, want)
	}
}

func TestPassThroughSuppressesWaitsForAcksAndRestores(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})

	p1, p2 := &fakePointer{}, &fakePointer{}
	s1 := registerTestSurface(t, c, func(bool) {})
	s2 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s1, p1.handler)
	setPointer(t, s2, p2.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t) // one suppress pass reaches every participant
	wantApplies(t, p1, []bool{true})
	wantApplies(t, p2, []bool{true})
	select {
	case <-fnRan:
		t.Fatal("fn ran before the first acknowledgment")
	default:
	}
	p1.complete(t, 0, nil)
	select {
	case <-fnRan:
		t.Fatal("fn ran before the last acknowledgment")
	default:
	}
	p2.complete(t, 0, nil)
	waitSignal(t, fnRan, "capture fn")

	loop.runNext(t) // one restore pass on final release
	wantApplies(t, p1, []bool{true, false})
	wantApplies(t, p2, []bool{true, false})
	select {
	case err := <-result:
		t.Fatalf("PassThrough returned before restore acknowledgments: %v", err)
	default:
	}
	p1.complete(t, 1, nil)
	select {
	case err := <-result:
		t.Fatalf("PassThrough returned before the last restore acknowledgment: %v", err)
	default:
	}
	p2.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}

func TestPassThroughPrecanceled(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	err := c.PassThrough(ctx, func() error { called = true; return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("fn called for a canceled PassThrough")
	}
	if len(loop.queue) != 0 {
		t.Fatal("a canceled PassThrough dispatched to the main loop")
	}
	if got := p.applied(); len(got) != 0 {
		t.Fatalf("participant applied for a canceled PassThrough: %v", got)
	}
}

func TestPassThroughCancelWhileWaiting(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	ctx, cancel := context.WithCancel(context.Background())
	called := false
	result := startPass(c, ctx, func() error { called = true; return nil })
	loop.runNext(t) // suppress pass
	wantApplies(t, p, []bool{true})
	cancel()
	if err := receivePass(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("fn called after cancellation")
	}

	// The canceled waiter's release still restores what was pushed.
	loop.runNext(t) // restore pass
	wantApplies(t, p, []bool{true, false})
	p.complete(t, 0, nil) // the stale suppress done is inert
	p.complete(t, 1, nil) // restore ack
}

func TestPassThroughQueuedSuppressAfterCancel(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	ctx, cancel := context.WithCancel(context.Background())
	called := false
	result := startPass(c, ctx, func() error { called = true; return nil })
	suppress := loop.pop(t)
	cancel()
	if err := receivePass(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}

	// A canceled session must not suppress later when its stale callback
	// reaches the main loop.
	loop.run(suppress)
	loop.runAll()
	if called {
		t.Fatal("fn called after cancellation")
	}
	if got := p.applied(); len(got) != 0 {
		t.Fatalf("stale suppress applied to a participant: %v", got)
	}
}

func TestPassThroughOverlappingWaitersShareSession(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	firstFnRan := make(chan struct{})
	firstRelease := make(chan struct{})
	first := startPass(c, context.Background(), func() error {
		close(firstFnRan)
		<-firstRelease
		return nil
	})
	loop.runNext(t) // the shared suppress pass
	p.complete(t, 0, nil)
	waitSignal(t, firstFnRan, "first fn")

	secondFnRan := make(chan struct{})
	second := startPass(c, context.Background(), func() error {
		close(secondFnRan)
		return nil
	})
	waitSignal(t, secondFnRan, "second fn")
	wantApplies(t, p, []bool{true})
	if err := receivePass(t, second); err != nil {
		t.Fatalf("second PassThrough: %v", err)
	}
	// A non-final release must not restore.
	wantApplies(t, p, []bool{true})
	if len(loop.queue) != 0 {
		t.Fatal("a non-final release dispatched a restore")
	}

	close(firstRelease)
	loop.runNext(t) // the final release restores once
	wantApplies(t, p, []bool{true, false})
	p.complete(t, 1, nil)
	if err := receivePass(t, first); err != nil {
		t.Fatalf("first PassThrough: %v", err)
	}
}

func TestPassThroughNestedSharesSession(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	innerApplies := make(chan int, 2)
	result := startPass(c, context.Background(), func() error {
		if err := c.PassThrough(context.Background(), func() error {
			innerApplies <- len(p.applied())
			return nil
		}); err != nil {
			return fmt.Errorf("nested PassThrough: %w", err)
		}
		innerApplies <- len(p.applied())
		return nil
	})
	loop.runNext(t)
	p.complete(t, 0, nil)
	if got := receiveWithin(t, innerApplies, "nested fn"); got != 1 {
		t.Fatalf("nested fn saw %d applies, want 1", got)
	}
	if got := receiveWithin(t, innerApplies, "post-nested applies"); got != 1 {
		t.Fatalf("nested release changed applies: %d", got)
	}
	loop.runNext(t) // only the outermost release restores
	p.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	wantApplies(t, p, []bool{true, false})
}

func TestPassThroughFailedCallbackNeverCallsFn(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	ok, failing := &fakePointer{}, &fakePointer{}
	s1 := registerTestSurface(t, c, func(bool) {})
	s2 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s1, ok.handler)
	setPointer(t, s2, failing.handler)
	errBoom := errors.New("region update failed")

	waiting1 := &observedContext{Context: context.Background(), waiting: make(chan struct{})}
	waiting2 := &observedContext{Context: context.Background(), waiting: make(chan struct{})}
	var firstCalled, secondCalled atomic.Bool
	first := startPass(c, waiting1, func() error { firstCalled.Store(true); return nil })
	second := startPass(c, waiting2, func() error { secondCalled.Store(true); return nil })
	loop.runNext(t) // the shared suppress pass
	waitSignal(t, waiting1.waiting, "first waiter")
	waitSignal(t, waiting2.waiting, "second waiter")
	ok.complete(t, 0, nil)
	failing.complete(t, 0, errBoom)

	// The restore pass reaches every participant that was pushed, including
	// the failed one: its region may have been applied before the failure
	// was reported.
	loop.runNext(t) // restore pass
	wantApplies(t, ok, []bool{true, false})
	wantApplies(t, failing, []bool{true, false})
	ok.complete(t, 1, nil)
	failing.complete(t, 1, nil)
	if err := receivePass(t, first); !errors.Is(err, errBoom) {
		t.Fatalf("first PassThrough error = %v, want %v", err, errBoom)
	}
	if err := receivePass(t, second); !errors.Is(err, errBoom) {
		t.Fatalf("second PassThrough error = %v, want %v", err, errBoom)
	}
	if firstCalled.Load() || secondCalled.Load() {
		t.Fatal("fn ran after a failed acquisition")
	}
}

func TestPassThroughFnErrorRestoresAndPropagates(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)
	fnErr := errors.New("the action failed")

	result := startPass(c, context.Background(), func() error { return fnErr })
	loop.runNext(t)
	p.complete(t, 0, nil)
	loop.runNext(t) // restore even on fn error
	wantApplies(t, p, []bool{true, false})
	p.complete(t, 1, nil)
	if err := receivePass(t, result); !errors.Is(err, fnErr) {
		t.Fatalf("error = %v, want fn error", err)
	}
}

func TestPassThroughSuccessfulFnSurvivesCancelAndClose(t *testing.T) {
	t.Run("cancel inside fn", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		ctx, cancel := context.WithCancel(context.Background())
		result := startPass(c, ctx, func() error {
			cancel()
			return nil
		})
		waitApplies(t, p, 1)
		p.complete(t, 0, nil)
		if err := receivePass(t, result); err != nil {
			t.Fatalf("PassThrough = %v, want nil after a successful fn", err)
		}
		wantApplies(t, p, []bool{true, false})
		p.complete(t, 1, nil) // tidy: the interrupted restore ack still arrives
	})

	t.Run("close inside fn", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		result := startPass(c, context.Background(), func() error {
			c.Close()
			return nil
		})
		waitApplies(t, p, 1)
		p.complete(t, 0, nil)
		if err := receivePass(t, result); err != nil {
			t.Fatalf("PassThrough = %v, want nil after a successful fn", err)
		}
		wantApplies(t, p, []bool{true}) // teardown owes no restore dispatch
	})
}

func TestPassThroughRestoreFailurePropagates(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p1, p2 := &fakePointer{}, &fakePointer{}
	s1 := registerTestSurface(t, c, func(bool) {})
	s2 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s1, p1.handler)
	setPointer(t, s2, p2.handler)
	errBoom := errors.New("region restore failed")

	result := startPass(c, context.Background(), func() error { return nil })
	loop.runNext(t)
	p1.complete(t, 0, nil)
	p2.complete(t, 0, nil)
	loop.runNext(t) // restore pass
	p1.complete(t, 1, nil)
	p2.complete(t, 1, errBoom)
	if err := receivePass(t, result); !errors.Is(err, errBoom) {
		t.Fatalf("error = %v, want restore failure", err)
	}
}

func TestPassThroughAcquireDuringPendingRestore(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	firstFnRan := make(chan struct{})
	releaseFn := make(chan struct{})
	first := startPass(c, context.Background(), func() error {
		close(firstFnRan)
		<-releaseFn
		return nil
	})
	loop.runNext(t) // suppress pass 1
	p.complete(t, 0, nil)
	waitSignal(t, firstFnRan, "first fn")
	close(releaseFn)
	loop.runNext(t) // restore pass 1, still unacknowledged
	wantApplies(t, p, []bool{true, false})

	// A new acquisition while the previous restore is in flight must
	// re-suppress and wait for a fresh acknowledgment.
	secondFnRan := make(chan struct{})
	second := startPass(c, context.Background(), func() error {
		close(secondFnRan)
		return nil
	})
	loop.runNext(t) // suppress pass 2
	wantApplies(t, p, []bool{true, false, true})
	select {
	case <-secondFnRan:
		t.Fatal("fn ran before the new suppress pass was acknowledged")
	default:
	}
	p.complete(t, 1, nil) // the superseded restore ack is stale and inert
	select {
	case <-secondFnRan:
		t.Fatal("a stale restore ack finished the new session")
	default:
	}
	p.complete(t, 2, nil)
	waitSignal(t, secondFnRan, "second fn")
	if err := receivePass(t, first); err != nil {
		t.Fatalf("first PassThrough: %v", err)
	}

	loop.runNext(t) // restore pass 2
	p.complete(t, 3, nil)
	if err := receivePass(t, second); err != nil {
		t.Fatalf("second PassThrough: %v", err)
	}
	wantApplies(t, p, []bool{true, false, true, false})
}

func TestPassThroughStaleAcknowledgment(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	old, current := &fakePointer{}, &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, old.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t) // suppress pass reaches the old handler
	wantApplies(t, old, []bool{true})

	// Replacing the participant mid-apply re-pushes the intent to the new
	// handler and makes the outstanding apply stale.
	setPointer(t, s, current.handler)
	wantApplies(t, current, []bool{true})

	// A stale done is consumed without finishing the session or mutating
	// state.
	old.complete(t, 0, nil)
	select {
	case <-fnRan:
		t.Fatal("fn ran on a stale acknowledgment")
	default:
	}
	current.complete(t, 0, nil)
	waitSignal(t, fnRan, "capture fn")

	loop.runNext(t) // restore pass reaches the current handler only
	wantApplies(t, current, []bool{true, false})
	wantApplies(t, old, []bool{true})
	current.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}

func TestPassThroughLateRegistration(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p1 := &fakePointer{}
	s1 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s1, p1.handler)

	fnStarted := make(chan struct{})
	releaseFn := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnStarted)
		<-releaseFn
		return nil
	})
	loop.runNext(t) // suppress pass covers only the first participant

	// A participant registering while the barrier is open joins it.
	p2 := &fakePointer{}
	s2 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s2, p2.handler)
	wantApplies(t, p2, []bool{true})
	p1.complete(t, 0, nil)
	select {
	case <-fnStarted:
		t.Fatal("fn ran before a late-registered participant acknowledged")
	default:
	}
	p2.complete(t, 0, nil)
	waitSignal(t, fnStarted, "capture fn")

	// A participant registering after the barrier is suppressed at once
	// without blocking the running call.
	p3 := &fakePointer{}
	s3 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s3, p3.handler)
	wantApplies(t, p3, []bool{true})
	p3.complete(t, 0, nil)
	close(releaseFn)

	loop.runNext(t) // final restore reaches every suppressed participant
	for _, p := range []*fakePointer{p1, p2, p3} {
		wantApplies(t, p, []bool{true, false})
		p.complete(t, 1, nil)
	}
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}

func TestPassThroughUnregisterConsumesPendingApply(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p1, p2 := &fakePointer{}, &fakePointer{}
	s1 := registerTestSurface(t, c, func(bool) {})
	s2 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s1, p1.handler)
	setPointer(t, s2, p2.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t)

	// Tearing a surface down mid-apply consumes its outstanding
	// acknowledgment so the session cannot hang on a dead participant.
	s2.Unregister()
	p1.complete(t, 0, nil)
	waitSignal(t, fnRan, "capture fn")
	// A done arriving after unregister is an inert no-op.
	p2.complete(t, 0, nil)

	loop.runNext(t) // restore reaches only the live participant
	wantApplies(t, p1, []bool{true, false})
	wantApplies(t, p2, []bool{true})
	p1.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}

func TestPassThroughIndependentOfHideForCapture(t *testing.T) {
	loop := newManualLoop()
	var syncCalls atomic.Int32
	c := newTestCoordinator(t, loop.dispatch, func() { syncCalls.Add(1) })
	vis := &fakeSurface{}
	s := registerTestSurface(t, c, vis.setVisible)
	s.SetVisible(true)
	loop.runAll()
	vis.clearHistory()

	p := &fakePointer{}
	setPointer(t, s, p.handler)

	passFnRan := make(chan struct{})
	releasePassFn := make(chan struct{})
	passResult := startPass(c, context.Background(), func() error {
		close(passFnRan)
		<-releasePassFn
		return nil
	})
	loop.runNext(t) // pointer suppress pass first, so no FIFO assumption below
	wantApplies(t, p, []bool{true})

	hideFnRan := make(chan struct{})
	hideResult := startHide(c, context.Background(), func() error {
		close(hideFnRan)
		return nil
	})
	loop.runNext(t) // hide batch: unmap + compositor sync
	waitSignal(t, hideFnRan, "hide fn")
	loop.runNext(t) // hide release restores visibility
	if err := receivePass(t, hideResult); err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}
	if got := vis.history(); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("visibility changes = %v, want [false true]", got)
	}
	// Pointer suppression is untouched and still waits for its own acks.
	wantApplies(t, p, []bool{true})
	select {
	case <-passFnRan:
		t.Fatal("pointer fn ran without acknowledgment")
	default:
	}

	p.complete(t, 0, nil)
	waitSignal(t, passFnRan, "pass fn")
	close(releasePassFn)
	loop.runNext(t) // pointer restore
	wantApplies(t, p, []bool{true, false})
	p.complete(t, 1, nil)
	if err := receivePass(t, passResult); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls = %d, want 1: pass-through never needs a compositor sync", got)
	}
}

func TestPassThroughShutdown(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)
		c.Close()
		c.Close()
		called := false
		err := c.PassThrough(context.Background(), func() error { called = true; return nil })
		if !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
		if called {
			t.Fatal("fn called after shutdown")
		}
		if err := s.SetPointerHandler(p.handler); !errors.Is(err, ErrShutdown) {
			t.Fatalf("SetPointerHandler error = %v, want ErrShutdown", err)
		}
		if s.PointerSuppressed() {
			t.Fatal("suppressed after Close")
		}
	})

	t.Run("queued suppress", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)
		called := false
		result := startPass(c, context.Background(), func() error { called = true; return nil })
		suppress := loop.pop(t)
		c.Close()
		if err := receivePass(t, result); !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
		loop.run(suppress)
		loop.runAll()
		if called {
			t.Fatal("fn called after shutdown")
		}
		if got := p.applied(); len(got) != 0 {
			t.Fatalf("stale suppress applied after shutdown: %v", got)
		}
	})

	t.Run("waiting for acks", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)
		called := false
		result := startPass(c, context.Background(), func() error { called = true; return nil })
		waitApplies(t, p, 1)
		c.Close()
		if err := receivePass(t, result); !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
		if called {
			t.Fatal("fn called after shutdown")
		}
		p.complete(t, 0, nil) // a done after shutdown is inert
	})

	t.Run("during fn", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)
		fnStarted := make(chan struct{})
		allowReturn := make(chan struct{})
		result := startPass(c, context.Background(), func() error {
			close(fnStarted)
			<-allowReturn
			return nil
		})
		waitApplies(t, p, 1)
		p.complete(t, 0, nil)
		waitSignal(t, fnStarted, "capture fn")
		c.Close()
		close(allowReturn)
		if err := receivePass(t, result); err != nil {
			t.Fatalf("PassThrough = %v, want nil after a successful fn despite shutdown", err)
		}
	})
}

func TestPointerSuppressed(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)
	if s.PointerSuppressed() {
		t.Fatal("suppressed with no active PassThrough")
	}

	suppressedInFn := make(chan bool, 1)
	result := startPass(c, context.Background(), func() error {
		suppressedInFn <- s.PointerSuppressed()
		return nil
	})
	loop.runNext(t)
	if !s.PointerSuppressed() {
		t.Fatal("not suppressed while PassThrough was acquiring")
	}
	p.complete(t, 0, nil)
	if !receiveWithin(t, suppressedInFn, "fn suppression state") {
		t.Fatal("PointerSuppressed false inside fn")
	}
	loop.runNext(t)
	p.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	if s.PointerSuppressed() {
		t.Fatal("still suppressed after final release")
	}
}

func TestSetPointerHandlerRemoval(t *testing.T) {
	c := newTestCoordinator(t, inlineDispatch, func() {})
	s := registerTestSurface(t, c, func(bool) {})
	if err := s.SetPointerHandler(nil); err != nil {
		t.Fatalf("removing an unset handler: %v", err)
	}
	p := &fakePointer{}
	setPointer(t, s, p.handler)
	setPointer(t, s, nil)
	setPointer(t, s, nil) // removal is idempotent
	if err := c.PassThrough(context.Background(), func() error { return nil }); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	if got := p.applied(); len(got) != 0 {
		t.Fatalf("removed handler received applies: %v", got)
	}

	s.Unregister()
	if err := s.SetPointerHandler(p.handler); err != nil {
		t.Fatalf("SetPointerHandler on an unregistered surface: %v", err)
	}

	s2 := registerTestSurface(t, c, func(bool) {})
	c.Close()
	if err := s2.SetPointerHandler(p.handler); !errors.Is(err, ErrShutdown) {
		t.Fatalf("SetPointerHandler after Close = %v, want ErrShutdown", err)
	}
}

func TestPassThroughSkipsNonParticipants(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	registerTestSurface(t, c, func(bool) {}) // no pointer handler
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t) // suppress pass: only the participant is invoked
	p.complete(t, 0, nil)
	waitSignal(t, fnRan, "capture fn")
	loop.runNext(t)
	p.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	wantApplies(t, p, []bool{true, false})
}

func TestPassThroughSynchronousAcknowledgment(t *testing.T) {
	// A participant that confirms inside the apply must not deadlock.
	p := &fakePointer{}
	sync := func(ignore bool, done func(error)) {
		p.handler(ignore, done)
		done(nil)
	}
	c := newTestCoordinator(t, inlineDispatch, func() {})
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, sync)
	if err := c.PassThrough(context.Background(), func() error { return nil }); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	wantApplies(t, p, []bool{true, false})
}

func TestPassThroughNilFn(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	result := startPass(c, context.Background(), nil)
	loop.runNext(t)
	p.complete(t, 0, nil)
	loop.runNext(t) // restore runs even without fn
	p.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	wantApplies(t, p, []bool{true, false})
}

func TestPassThroughRegisterBeforeSuppressBatch(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p1 := &fakePointer{}
	s1 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s1, p1.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	// The suppress pass is dispatched but has not run. A participant
	// registering now is enrolled by the batch, not pushed individually: a
	// synchronous acknowledgment must neither close the session before the
	// batch ran nor cause a double push.
	suppress := loop.pop(t)
	p2 := &fakePointer{}
	sync2 := func(ignore bool, done func(error)) {
		p2.handler(ignore, done)
		done(nil)
	}
	s2 := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s2, sync2)
	if got := p2.applied(); len(got) != 0 {
		t.Fatalf("participant pushed before the suppress batch: %v", got)
	}
	select {
	case <-fnRan:
		t.Fatal("fn ran before the suppress batch")
	default:
	}

	loop.run(suppress) // suppress batch enrolls both participants exactly once
	wantApplies(t, p1, []bool{true})
	wantApplies(t, p2, []bool{true})
	select {
	case <-fnRan:
		t.Fatal("fn ran before the delayed participant acknowledged")
	default:
	}
	p1.complete(t, 0, nil)
	waitSignal(t, fnRan, "capture fn")

	loop.runNext(t) // restore pass
	wantApplies(t, p1, []bool{true, false})
	wantApplies(t, p2, []bool{true, false})
	p1.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}

func TestPassThroughHandlerReplacementRetiresOldApply(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	old, current := &fakePointer{}, &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, old.handler)
	errBoom := errors.New("stale region failure")

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t) // suppress pass pushes the old handler
	wantApplies(t, old, []bool{true})

	setPointer(t, s, current.handler)
	wantApplies(t, current, []bool{true})

	// The new handler governs the surface: its acknowledgment alone finishes
	// the acquisition even though the old one never arrives.
	current.complete(t, 0, nil)
	waitSignal(t, fnRan, "capture fn")

	// A failure from the retired apply is inert: it must not poison the
	// session or the result.
	old.complete(t, 0, errBoom)
	loop.runNext(t) // restore pass
	wantApplies(t, current, []bool{true, false})
	current.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough = %v, want nil despite the stale failure", err)
	}
}

func TestPassThroughHandlerRemovalCompletesPromptly(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t) // suppress pass
	wantApplies(t, p, []bool{true})

	// Removing the participant retires its outstanding apply: the session
	// finishes without the done ever being called.
	setPointer(t, s, nil)
	waitSignal(t, fnRan, "capture fn")
	loop.runNext(t) // restore pass finds no handler on the surface
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
	wantApplies(t, p, []bool{true})
}

func TestPassThroughRestoreErrorSurvivesCancellation(t *testing.T) {
	run := func(t *testing.T, restoreErr error) {
		t.Helper()
		var dispatches atomic.Int32
		restoreHeld := make(chan struct{})
		allowDispatchReturn := make(chan struct{})
		dispatch := func(fn func()) {
			fn()
			if dispatches.Add(1) == 2 {
				close(restoreHeld)
				<-allowDispatchReturn
			}
		}
		c := newTestCoordinator(t, dispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		ctx, cancel := context.WithCancel(context.Background())
		result := startPass(c, ctx, func() error { return nil })
		waitApplies(t, p, 1) // suppress pass
		p.complete(t, 0, nil)
		waitSignal(t, restoreHeld, "restore dispatch")
		wantApplies(t, p, []bool{true, false})

		// Hold the release inside dispatch until both the restore failure and
		// cancellation are settled. The actual barrier failure must win as the
		// whole result even when it itself matches ctx.Err.
		var releaseOnce sync.Once
		releaseDispatch := func() { releaseOnce.Do(func() { close(allowDispatchReturn) }) }
		defer releaseDispatch()
		cancel()
		p.complete(t, 1, restoreErr)
		releaseDispatch()
		if err := receivePass(t, result); err != restoreErr {
			t.Fatalf("error = %v, want exactly the settled restore failure %v", err, restoreErr)
		}
	}

	t.Run("distinct failure", func(t *testing.T) {
		run(t, errors.New("region restore failed"))
	})
	t.Run("cancellation-shaped failure", func(t *testing.T) {
		run(t, fmt.Errorf("region restore failed: %w", context.Canceled))
	})
}

func TestPassThroughJoinsRestoreError(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)
	errFn := errors.New("the action failed")
	errRestore := errors.New("region restore failed")

	result := startPass(c, context.Background(), func() error { return errFn })
	loop.runNext(t)
	p.complete(t, 0, nil)
	loop.runNext(t) // restore pass
	p.complete(t, 1, errRestore)
	err := receivePass(t, result)
	if !errors.Is(err, errFn) {
		t.Fatalf("error = %v, want fn error joined", err)
	}
	if !errors.Is(err, errRestore) {
		t.Fatalf("error = %v, want restore error joined", err)
	}
}

func TestPassThroughReleasesOnPanic(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	result := make(chan error, 1)
	panicValue := make(chan any, 1)
	go func() {
		defer func() { panicValue <- recover() }()
		result <- c.PassThrough(context.Background(), func() error {
			panic("action blew up")
		})
	}()
	loop.runNext(t) // suppress pass
	p.complete(t, 0, nil)

	// A panicking fn still releases: the restore pass runs before the panic
	// continues unwinding.
	loop.runNext(t) // restore pass
	wantApplies(t, p, []bool{true, false})
	p.complete(t, 1, nil)
	if got := receiveWithin(t, panicValue, "panic"); got == nil {
		t.Fatal("panic did not propagate")
	}
	select {
	case err := <-result:
		t.Fatalf("panicking PassThrough returned: %v", err)
	default:
	}

	// The coordinator is not wedged: a new PassThrough works.
	result2 := startPass(c, context.Background(), func() error { return nil })
	loop.runNext(t)
	p.complete(t, 2, nil)
	loop.runNext(t)
	p.complete(t, 3, nil)
	if err := receivePass(t, result2); err != nil {
		t.Fatalf("PassThrough after panic: %v", err)
	}
}

func TestPassThroughInterruptedRestoreWait(t *testing.T) {
	t.Run("cancel after successful fn", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		ctx, cancel := context.WithCancel(context.Background())
		result := startPass(c, ctx, func() error { return nil })
		loop.runNext(t) // suppress pass
		p.complete(t, 0, nil)
		loop.runNext(t) // restore pass pushed, wait in progress
		wantApplies(t, p, []bool{true, false})

		// Cancellation still bounds the restore wait, but the performed fn
		// is a success and must not be rewritten as ctx.Err.
		cancel()
		if err := receivePass(t, result); err != nil {
			t.Fatalf("PassThrough = %v, want nil after a successful fn", err)
		}
		p.complete(t, 1, nil) // tidy: the restore ack still arrives
	})

	t.Run("shutdown after successful fn", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		result := startPass(c, context.Background(), func() error { return nil })
		loop.runNext(t) // suppress pass
		p.complete(t, 0, nil)
		loop.runNext(t) // restore pass pushed, wait in progress
		wantApplies(t, p, []bool{true, false})

		c.Close()
		if err := receivePass(t, result); err != nil {
			t.Fatalf("PassThrough = %v, want nil after a successful fn", err)
		}
		p.complete(t, 1, nil) // tidy: the restore ack still arrives
	})
}

func TestPassThroughNilFnInterruptedRestoreWait(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		ctx, cancel := context.WithCancel(context.Background())
		result := startPass(c, ctx, nil)
		loop.runNext(t) // suppress pass
		p.complete(t, 0, nil)
		loop.runNext(t) // restore pass pushed, wait in progress
		wantApplies(t, p, []bool{true, false})

		// Nil fn performs no action whose success could be preserved, so the
		// interrupted restoration wait still reports the cancellation.
		cancel()
		if err := receivePass(t, result); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		p.complete(t, 1, nil) // tidy: the restore ack still arrives
	})

	t.Run("shutdown", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() {})
		p := &fakePointer{}
		s := registerTestSurface(t, c, func(bool) {})
		setPointer(t, s, p.handler)

		result := startPass(c, context.Background(), nil)
		loop.runNext(t) // suppress pass
		p.complete(t, 0, nil)
		loop.runNext(t) // restore pass pushed, wait in progress
		wantApplies(t, p, []bool{true, false})

		c.Close()
		if err := receivePass(t, result); !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
		p.complete(t, 1, nil) // tidy: the restore ack still arrives
	})
}

func TestPointerSuppressedFollowsActualPush(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	result := startPass(c, context.Background(), func() error { return nil })
	suppress := loop.pop(t)
	// Acquired but not yet enrolled: no push reached this surface, so it
	// must not report suppression. A map or remap in this window comes up
	// normal and is covered by the enrollment push itself.
	if s.PointerSuppressed() {
		t.Fatal("suppressed before the enrollment batch")
	}
	loop.run(suppress)
	wantApplies(t, p, []bool{true})
	if !s.PointerSuppressed() {
		t.Fatal("not suppressed after the enrollment push")
	}
	p.complete(t, 0, nil)
	loop.runNext(t) // restore pass pushes the restore
	wantApplies(t, p, []bool{true, false})
	if s.PointerSuppressed() {
		t.Fatal("still suppressed after the restore push")
	}
	p.complete(t, 1, nil)
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}

func TestPointerSuppressedCanceledBatch(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	ctx, cancel := context.WithCancel(context.Background())
	called := false
	result := startPass(c, ctx, func() error { called = true; return nil })
	suppress := loop.pop(t)
	// The batch never ran: nothing was pushed, so nothing is owed and the
	// surface must read unsuppressed throughout.
	if s.PointerSuppressed() {
		t.Fatal("suppressed before the enrollment batch")
	}
	cancel()
	if err := receivePass(t, result); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	loop.run(suppress) // stale: skips enrollment
	loop.runAll()      // restore pass: nothing was pushed, nothing to restore
	if called {
		t.Fatal("fn called after cancellation")
	}
	if got := p.applied(); len(got) != 0 {
		t.Fatalf("stale batch pushed: %v", got)
	}
	if s.PointerSuppressed() {
		t.Fatal("suppressed after a canceled batch")
	}
}

func TestPointerSuppressedUnregisterMidSuppression(t *testing.T) {
	loop := newManualLoop()
	c := newTestCoordinator(t, loop.dispatch, func() {})
	p := &fakePointer{}
	s := registerTestSurface(t, c, func(bool) {})
	setPointer(t, s, p.handler)

	fnRan := make(chan struct{})
	result := startPass(c, context.Background(), func() error {
		close(fnRan)
		return nil
	})
	loop.runNext(t) // suppress pass
	wantApplies(t, p, []bool{true})
	if !s.PointerSuppressed() {
		t.Fatal("not suppressed after the enrollment push")
	}
	s.Unregister()
	if s.PointerSuppressed() {
		t.Fatal("suppressed after unregister")
	}
	p.complete(t, 0, nil) // inert after unregister
	waitSignal(t, fnRan, "capture fn")
	loop.runNext(t) // restore pass: surface is gone, nothing pushed
	if err := receivePass(t, result); err != nil {
		t.Fatalf("PassThrough: %v", err)
	}
}
