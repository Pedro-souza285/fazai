package tools

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// drainWinCalls waits, at cleanup, for every in-process call the test abandoned to return its
// slot, so tests never share a busy slot. A test releases its blocked calls before it returns.
func drainWinCalls(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		deadline := time.Now().Add(5 * time.Second)
		for len(winCallSlots) > 0 {
			if time.Now().After(deadline) {
				t.Errorf("%d in-process calls still running after the test", len(winCallSlots))
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
}

// testWait bounds every wait in these tests: a hang fails the test instead of the run.
const testWait = 3 * time.Second

// newRelease returns a channel that blocked fakes wait on and a function that closes it once. It
// is also closed at cleanup, even after a Fatal, before drainWinCalls waits for the calls.
func newRelease(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

// waitClosed fails the test unless ch is closed within testWait.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testWait):
		t.Fatalf("%s did not happen within %s", what, testWait)
	}
}

func TestInProcessResults(t *testing.T) {
	drainWinCalls(t)
	o := inProcess(context.Background(), time.Second, func(context.Context) (int, error) { return 7, nil })
	if !o.returned || o.stop != nil || o.err != nil || o.val != 7 {
		t.Fatalf("%+v", o)
	}
	boom := errors.New("boom")
	o = inProcess(context.Background(), time.Second, func(context.Context) (int, error) { return 0, boom })
	if !o.returned || o.stop != nil || !errors.Is(o.err, boom) {
		t.Fatalf("%+v", o)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	o = inProcess(ctx, time.Second, func(context.Context) (int, error) { called = true; return 0, nil })
	if called || !errors.Is(o.stop, context.Canceled) || o.returned {
		t.Fatalf("pre-canceled: called %v, %+v", called, o)
	}
}

func TestInProcessTimeoutAbandons(t *testing.T) {
	drainWinCalls(t)
	release, _ := newRelease(t)
	start := time.Now()
	o := inProcess(context.Background(), 20*time.Millisecond, func(context.Context) (int, error) {
		<-release
		return 1, nil
	})
	if !errors.Is(o.stop, errTimedOut) || o.returned || time.Since(start) > 2*time.Second {
		t.Fatalf("%+v after %s", o, time.Since(start))
	}
}

// Abandoned calls keep their slots until they return, so retries against a hung OS call fail
// fast instead of piling up goroutines and threads.
func TestInProcessBoundsAbandonedCalls(t *testing.T) {
	drainWinCalls(t)
	release, releaseAll := newRelease(t)
	for i := 0; i < maxWinCalls; i++ {
		ctx, cancel := context.WithCancel(context.Background())
		o := inProcess(ctx, time.Minute, func(context.Context) (int, error) {
			cancel()  // the user cancels while the call is stuck in the OS
			<-release // ignores ctx, like a hung ShellExecute
			return 0, nil
		})
		cancel()
		if !errors.Is(o.stop, context.Canceled) || o.returned {
			t.Fatalf("call %d: %+v", i, o)
		}
	}
	called := false
	o := inProcess(context.Background(), time.Minute, func(context.Context) (int, error) { called = true; return 0, nil })
	if called || !errors.Is(o.stop, errWinBusy) {
		t.Fatalf("with every slot held: called %v, %+v", called, o)
	}
	releaseAll()
	deadline := time.Now().Add(testWait)
	for len(winCallSlots) > 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d slots still held after the release", len(winCallSlots))
		}
		time.Sleep(5 * time.Millisecond)
	}
	o = inProcess(context.Background(), time.Minute, func(context.Context) (int, error) { return 1, nil })
	if !o.returned || o.val != 1 {
		t.Fatalf("after release: %+v", o)
	}
}

// actOnce is a blocked fake OS call: once released it performs its effect only if its context is
// still live, and reports which it did on acted.
func actOnce(release <-chan struct{}, acted chan<- bool) func(context.Context) (int, error) {
	return func(ctx context.Context) (int, error) {
		<-release
		if err := ctx.Err(); err != nil {
			acted <- false
			return 0, err
		}
		acted <- true // the simulated effect
		return 1, nil
	}
}

func wantNoLateEffect(t *testing.T, acted <-chan bool) {
	t.Helper()
	select {
	case a := <-acted:
		if a {
			t.Fatal("the abandoned call still acted after inProcess returned")
		}
	case <-time.After(testWait):
		t.Fatal("the released call never finished")
	}
}

// A call abandoned on timeout must not act afterwards: its context ends with the wait, so the
// effect it was about to start (COM init done, clipboard finally free) is skipped.
func TestInProcessTimedOutCallCannotActLater(t *testing.T) {
	drainWinCalls(t)
	release, releaseAll := newRelease(t)
	acted := make(chan bool, 1)
	o := inProcess(context.Background(), 20*time.Millisecond, actOnce(release, acted))
	if !errors.Is(o.stop, errTimedOut) || o.returned {
		t.Fatalf("%+v", o)
	}
	releaseAll()
	wantNoLateEffect(t, acted)
}

// A call abandoned on cancel sees the cancel too.
func TestInProcessCanceledCallCannotActLater(t *testing.T) {
	drainWinCalls(t)
	release, releaseAll := newRelease(t)
	acted := make(chan bool, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	act := actOnce(release, acted)
	o := inProcess(ctx, time.Minute, func(ctx context.Context) (int, error) {
		cancel()
		return act(ctx)
	})
	if !errors.Is(o.stop, context.Canceled) || o.returned {
		t.Fatalf("%+v", o)
	}
	releaseAll()
	wantNoLateEffect(t, acted)
}

// A call that returns in time still gets a context that ends once inProcess returns: anything it
// left running (a goroutine of its own) cannot act later either.
func TestInProcessContextEndsOnReturn(t *testing.T) {
	drainWinCalls(t)
	var got context.Context
	o := inProcess(context.Background(), time.Second, func(ctx context.Context) (int, error) { got = ctx; return 1, nil })
	if !o.returned || o.stop != nil {
		t.Fatalf("%+v", o)
	}
	select {
	case <-got.Done():
	case <-time.After(testWait):
		t.Fatal("fn's context still live after inProcess returned")
	}
}
