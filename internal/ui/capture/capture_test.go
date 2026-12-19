package capture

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

const testTimeout = 2 * time.Second

func inlineDispatch(fn func()) { fn() }

func newTestCoordinator(t *testing.T, dispatch Dispatch, syncFn Sync) *Coordinator {
	t.Helper()
	c, err := New(dispatch, syncFn)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(c.Close)
	return c
}

func registerTestSurface(t *testing.T, c *Coordinator, setter func(bool)) *Surface {
	t.Helper()
	surface, err := c.RegisterSurface(setter)
	if err != nil {
		t.Fatalf("RegisterSurface: %v", err)
	}
	return surface
}

type manualLoop struct {
	queue chan func()
}

func newManualLoop() *manualLoop {
	return &manualLoop{queue: make(chan func(), 32)}
}

func (l *manualLoop) dispatch(fn func()) {
	l.queue <- fn
}

func (l *manualLoop) pop(t *testing.T) func() {
	t.Helper()
	select {
	case fn := <-l.queue:
		return fn
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for a dispatched callback")
		return nil
	}
}

func (l *manualLoop) runNext(t *testing.T) {
	t.Helper()
	l.run(l.pop(t))
}

func (l *manualLoop) runNextAsync(t *testing.T) <-chan struct{} {
	t.Helper()
	fn := l.pop(t)
	done := make(chan struct{})
	go func() {
		l.run(fn)
		close(done)
	}()
	return done
}

func (l *manualLoop) run(fn func()) {
	fn()
}

func (l *manualLoop) runAll() {
	for len(l.queue) > 0 {
		l.run(<-l.queue)
	}
}

type fakeSurface struct {
	mu      sync.Mutex
	visible bool
	changes []bool
}

func (s *fakeSurface) setVisible(visible bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.visible = visible
	s.changes = append(s.changes, visible)
}

func (s *fakeSurface) isVisible() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.visible
}

func (s *fakeSurface) history() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.changes...)
}

func (s *fakeSurface) clearHistory() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changes = nil
}

func startHide(c *Coordinator, ctx context.Context, fn func() error) <-chan error {
	result := make(chan error, 1)
	go func() { result <- c.HideForCapture(ctx, fn) }()
	return result
}

// observedContext signals when HideForCapture has acquired a session and reached its wait.
type observedContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *observedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func receiveResult(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(testTimeout):
		t.Fatal("timed out waiting for HideForCapture")
		return nil
	}
}

func waitSignal(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for %s", description)
	}
}

func TestNewRequiresHooks(t *testing.T) {
	if _, err := New(nil, func() {}); !errors.Is(err, ErrNilDispatch) {
		t.Fatalf("New with nil dispatch error = %v, want ErrNilDispatch", err)
	}
	if _, err := New(inlineDispatch, nil); !errors.Is(err, ErrNilSync) {
		t.Fatalf("New with nil sync error = %v, want ErrNilSync", err)
	}
	c := newTestCoordinator(t, inlineDispatch, func() {})
	if _, err := c.RegisterSurface(nil); !errors.Is(err, ErrNilSetter) {
		t.Fatalf("RegisterSurface with nil setter error = %v, want ErrNilSetter", err)
	}
}

func TestHideForCaptureUnmapsSyncsThenRestores(t *testing.T) {
	loop := newManualLoop()
	syncStarted := make(chan struct{})
	unblockSync := make(chan struct{})
	var syncCalls atomic.Int32
	c := newTestCoordinator(t, loop.dispatch, func() {
		syncCalls.Add(1)
		close(syncStarted)
		<-unblockSync
	})

	visible := &fakeSurface{}
	hidden := &fakeSurface{}
	visibleSurface := registerTestSurface(t, c, visible.setVisible)
	hiddenSurface := registerTestSurface(t, c, hidden.setVisible)
	visibleSurface.SetVisible(true)
	hiddenSurface.SetVisible(false)
	loop.runAll()
	visible.clearHistory()
	hidden.clearHistory()

	fnRan := make(chan struct{})
	var batchDone <-chan struct{}
	result := startHide(c, context.Background(), func() error {
		// If fn ran inside the dispatched hide batch, this handshake would deadlock the test.
		<-batchDone
		if visible.isVisible() || hidden.isVisible() {
			return errors.New("fn ran with a visible surface")
		}
		close(fnRan)
		return nil
	})
	batchDone = loop.runNextAsync(t)
	waitSignal(t, syncStarted, "compositor sync")
	if visible.isVisible() || hidden.isVisible() {
		t.Fatal("surfaces were not all unmapped before sync")
	}
	select {
	case <-fnRan:
		t.Fatal("fn ran before the compositor roundtrip completed")
	default:
	}

	close(unblockSync)
	waitSignal(t, batchDone, "hide batch")
	loop.runNext(t) // Last release restores on the main loop.
	if err := receiveResult(t, result); err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}
	waitSignal(t, fnRan, "capture fn")
	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls = %d, want 1", got)
	}
	if got := visible.history(); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("visible surface changes = %v, want [false true]", got)
	}
	if got := hidden.history(); !slices.Equal(got, []bool{false, false}) {
		t.Fatalf("hidden surface changes = %v, want [false false]", got)
	}
}

func TestHideForCaptureCancellation(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c := newTestCoordinator(t, inlineDispatch, func() { t.Error("sync called for a canceled capture") })
		called := false
		err := c.HideForCapture(ctx, func() error {
			called = true
			return nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if called {
			t.Fatal("fn called for a canceled capture")
		}
	})

	t.Run("queued hide after cancel", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() { t.Error("stale hide called sync") })
		surface := &fakeSurface{}
		registered := registerTestSurface(t, c, surface.setVisible)
		registered.SetVisible(true)
		loop.runAll()
		surface.clearHistory()

		ctx, cancel := context.WithCancel(context.Background())
		called := false
		result := startHide(c, ctx, func() error {
			called = true
			return nil
		})
		hide := loop.pop(t)
		cancel()
		if err := receiveResult(t, result); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}

		// A canceled session must not unmap later when its old callback reaches GTK.
		loop.run(hide)
		loop.runAll()
		if called {
			t.Fatal("fn called after cancellation")
		}
		if !surface.isVisible() {
			t.Fatal("surface was not left at its latest intended visibility")
		}
		for _, visible := range surface.history() {
			if !visible {
				t.Fatalf("stale hide unmapped the surface: %v", surface.history())
			}
		}
	})

	t.Run("during fn", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		surface := &fakeSurface{}
		registered := registerTestSurface(t, c, surface.setVisible)
		registered.SetVisible(true)
		ctx, cancel := context.WithCancel(context.Background())
		fnStarted := make(chan struct{})
		allowReturn := make(chan struct{})
		result := startHide(c, ctx, func() error {
			close(fnStarted)
			<-allowReturn
			return nil
		})
		waitSignal(t, fnStarted, "capture fn")
		cancel()
		select {
		case err := <-result:
			t.Fatalf("HideForCapture returned before fn after cancellation: %v", err)
		default:
		}
		close(allowReturn)
		if err := receiveResult(t, result); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if !surface.isVisible() {
			t.Fatal("surface was not restored after cancellation")
		}
	})
}

func TestHideForCaptureNestedSharesBarrier(t *testing.T) {
	var syncCalls atomic.Int32
	c := newTestCoordinator(t, inlineDispatch, func() { syncCalls.Add(1) })
	surface := &fakeSurface{}
	registered := registerTestSurface(t, c, surface.setVisible)
	registered.SetVisible(true)

	err := c.HideForCapture(context.Background(), func() error {
		if surface.isVisible() {
			return errors.New("surface visible in outer capture")
		}
		if err := c.HideForCapture(context.Background(), func() error {
			if surface.isVisible() {
				return errors.New("surface visible in nested capture")
			}
			return nil
		}); err != nil {
			return fmt.Errorf("nested capture: %w", err)
		}
		if surface.isVisible() {
			return errors.New("nested release restored the surface")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}
	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls = %d, want 1", got)
	}
	if !surface.isVisible() {
		t.Fatal("outer release did not restore the surface")
	}
}

func TestHideForCaptureConcurrentWaitersShareBarrier(t *testing.T) {
	syncStarted := make(chan struct{})
	unblockSync := make(chan struct{})
	var syncCalls atomic.Int32
	c := newTestCoordinator(t, inlineDispatch, func() {
		syncCalls.Add(1)
		close(syncStarted)
		<-unblockSync
	})
	surface := &fakeSurface{}
	registered := registerTestSurface(t, c, surface.setVisible)
	registered.SetVisible(true)

	firstStarted := make(chan struct{})
	allowFirstReturn := make(chan struct{})
	first := startHide(c, context.Background(), func() error {
		close(firstStarted)
		<-allowFirstReturn
		return nil
	})
	waitSignal(t, syncStarted, "compositor sync")
	secondStarted := make(chan struct{})
	allowSecondReturn := make(chan struct{})
	second := startHide(c, context.Background(), func() error {
		close(secondStarted)
		<-allowSecondReturn
		return nil
	})
	close(unblockSync)
	waitSignal(t, firstStarted, "first capture fn")
	waitSignal(t, secondStarted, "second capture fn")
	if got := syncCalls.Load(); got != 1 {
		t.Fatalf("sync calls = %d, want 1", got)
	}

	close(allowFirstReturn)
	if err := receiveResult(t, first); err != nil {
		t.Fatalf("first HideForCapture: %v", err)
	}
	if surface.isVisible() {
		t.Fatal("first release restored a surface while another capture was active")
	}
	close(allowSecondReturn)
	if err := receiveResult(t, second); err != nil {
		t.Fatalf("second HideForCapture: %v", err)
	}
	if !surface.isVisible() {
		t.Fatal("last release did not restore the surface")
	}
}

func TestHideForCaptureCanceledWaiterKeepsLiveCaptureHidden(t *testing.T) {
	syncStarted := make(chan struct{})
	unblockSync := make(chan struct{})
	c := newTestCoordinator(t, inlineDispatch, func() {
		close(syncStarted)
		<-unblockSync
	})
	surface := &fakeSurface{}
	registered := registerTestSurface(t, c, surface.setVisible)
	registered.SetVisible(true)

	firstStarted := make(chan struct{})
	first := startHide(c, context.Background(), func() error {
		if surface.isVisible() {
			return errors.New("surface visible in the live capture")
		}
		close(firstStarted)
		return nil
	})
	waitSignal(t, syncStarted, "compositor sync")

	ctx, cancel := context.WithCancel(context.Background())
	waiterCtx := &observedContext{Context: ctx, waiting: make(chan struct{})}
	var secondCalled atomic.Bool
	second := startHide(c, waiterCtx, func() error {
		secondCalled.Store(true)
		return nil
	})
	waitSignal(t, waiterCtx.waiting, "second waiter acquisition")
	cancel()
	if err := receiveResult(t, second); !errors.Is(err, context.Canceled) {
		t.Fatalf("second HideForCapture error = %v, want context.Canceled", err)
	}
	if secondCalled.Load() {
		t.Fatal("canceled waiter ran fn")
	}
	if surface.isVisible() {
		t.Fatal("canceling one waiter restored the live capture's surface")
	}
	select {
	case <-firstStarted:
		t.Fatal("live capture ran before its roundtrip completed")
	default:
	}

	close(unblockSync)
	waitSignal(t, firstStarted, "live capture fn")
	if err := receiveResult(t, first); err != nil {
		t.Fatalf("first HideForCapture: %v", err)
	}
	if !surface.isVisible() {
		t.Fatal("last live release did not restore the surface")
	}
}

func TestHideForCaptureRestoresLatestIntendedVisibility(t *testing.T) {
	syncStarted := make(chan struct{})
	unblockSync := make(chan struct{})
	c := newTestCoordinator(t, inlineDispatch, func() {
		close(syncStarted)
		<-unblockSync
	})
	initiallyHidden := &fakeSurface{}
	initiallyVisible := &fakeSurface{}
	hiddenSurface := registerTestSurface(t, c, initiallyHidden.setVisible)
	visibleSurface := registerTestSurface(t, c, initiallyVisible.setVisible)
	visibleSurface.SetVisible(true)

	fnStarted := make(chan struct{})
	result := startHide(c, context.Background(), func() error {
		close(fnStarted)
		return nil
	})
	waitSignal(t, syncStarted, "compositor sync")
	hiddenSurface.SetVisible(true)
	hiddenSurface.SetVisible(false)
	hiddenSurface.SetVisible(true)
	visibleSurface.SetVisible(false)
	if initiallyHidden.isVisible() || initiallyVisible.isVisible() {
		t.Fatal("a mid-hide update mapped a surface")
	}
	close(unblockSync)
	waitSignal(t, fnStarted, "capture fn")
	if err := receiveResult(t, result); err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}
	if !initiallyHidden.isVisible() {
		t.Fatal("latest show intent was not restored")
	}
	if initiallyVisible.isVisible() {
		t.Fatal("latest hide intent was not retained")
	}
}

func TestHideForCapturePropagatesErrorAndRestores(t *testing.T) {
	c := newTestCoordinator(t, inlineDispatch, func() {})
	surface := &fakeSurface{}
	registered := registerTestSurface(t, c, surface.setVisible)
	registered.SetVisible(true)
	captureErr := errors.New("capture failed")
	err := c.HideForCapture(context.Background(), func() error { return captureErr })
	if !errors.Is(err, captureErr) {
		t.Fatalf("error = %v, want capture error", err)
	}
	if !surface.isVisible() {
		t.Fatal("surface was not restored after fn error")
	}
}

func TestHideForCaptureShutdown(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		surface := &fakeSurface{}
		registered := registerTestSurface(t, c, surface.setVisible)
		c.Close()
		c.Close()
		registered.SetVisible(true)
		registered.Unregister()
		if _, err := c.RegisterSurface(surface.setVisible); !errors.Is(err, ErrShutdown) {
			t.Fatalf("RegisterSurface error = %v, want ErrShutdown", err)
		}
		called := false
		err := c.HideForCapture(context.Background(), func() error {
			called = true
			return nil
		})
		if !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
		if called {
			t.Fatal("fn called after shutdown")
		}
		if len(surface.history()) != 0 {
			t.Fatalf("visibility callbacks after shutdown: %v", surface.history())
		}
	})

	t.Run("queued hide", func(t *testing.T) {
		loop := newManualLoop()
		c := newTestCoordinator(t, loop.dispatch, func() { t.Error("sync called after shutdown") })
		surface := &fakeSurface{}
		registered := registerTestSurface(t, c, surface.setVisible)
		registered.SetVisible(true)
		loop.runAll()
		surface.clearHistory()
		called := false
		result := startHide(c, context.Background(), func() error {
			called = true
			return nil
		})
		hide := loop.pop(t)
		c.Close()
		if err := receiveResult(t, result); !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
		loop.run(hide)
		loop.runAll()
		if called {
			t.Fatal("fn called after shutdown")
		}
		if len(surface.history()) != 0 {
			t.Fatalf("stale hide changed visibility after shutdown: %v", surface.history())
		}
	})

	t.Run("during fn", func(t *testing.T) {
		c := newTestCoordinator(t, inlineDispatch, func() {})
		fnStarted := make(chan struct{})
		allowReturn := make(chan struct{})
		result := startHide(c, context.Background(), func() error {
			close(fnStarted)
			<-allowReturn
			return nil
		})
		waitSignal(t, fnStarted, "capture fn")
		c.Close()
		close(allowReturn)
		if err := receiveResult(t, result); !errors.Is(err, ErrShutdown) {
			t.Fatalf("error = %v, want ErrShutdown", err)
		}
	})
}

func TestSurfaceUnregister(t *testing.T) {
	c := newTestCoordinator(t, inlineDispatch, func() {})
	surface := &fakeSurface{}
	registered := registerTestSurface(t, c, surface.setVisible)
	registered.SetVisible(true)
	registered.Unregister()
	registered.Unregister()
	if err := c.HideForCapture(context.Background(), func() error { return nil }); err != nil {
		t.Fatalf("HideForCapture: %v", err)
	}
	if got := surface.history(); !slices.Equal(got, []bool{true}) {
		t.Fatalf("unregistered surface received callbacks: %v", got)
	}
}
