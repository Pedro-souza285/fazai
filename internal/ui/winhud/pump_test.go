package winhud

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

// loopPumpRig holds posted deliveries until the test runs them, as a busy UI thread would.
type loopPumpRig struct {
	p       *eventPump
	posted  []func()
	postErr error
	applied []core.Event
	fails   []error
	ended   int
}

func newLoopPumpRig() *loopPumpRig {
	r := &loopPumpRig{}
	r.p = &eventPump{
		post: func(fn func()) error {
			if r.postErr != nil {
				return r.postErr
			}
			r.posted = append(r.posted, fn)
			return nil
		},
		apply: func(ev core.Event) { r.applied = append(r.applied, ev) },
		fail:  func(err error) { r.fails = append(r.fails, err) },
		ended: func() { r.ended++ },
	}
	return r
}

func (r *loopPumpRig) run() {
	fns := r.posted
	r.posted = nil
	for _, fn := range fns {
		fn()
	}
}

func loopKinds(evs []core.Event) []core.EventKind {
	ks := make([]core.EventKind, len(evs))
	for i, ev := range evs {
		ks[i] = ev.Kind
	}
	return ks
}

func TestPumpKeepsOrderAndPostsOncePerBatch(t *testing.T) {
	r := newLoopPumpRig()
	in := []core.Event{
		{Kind: core.EvState, State: core.StateListening},
		{Kind: core.EvLevel, Level: 0.1},
		{Kind: core.EvLevel, Level: 0.2},
		{Kind: core.EvPartial, Text: "a"},
		{Kind: core.EvLevel, Level: 0.3},
		{Kind: core.EvAssistantDelta, Text: "x"},
		{Kind: core.EvAssistantDelta, Text: "y"},
		{Kind: core.EvState, State: core.StateThinking},
	}
	for _, ev := range in {
		r.p.push(ev)
	}
	if len(r.posted) != 1 {
		t.Fatalf("%d deliveries posted for one batch", len(r.posted))
	}
	r.run()
	want := []core.EventKind{core.EvState, core.EvLevel, core.EvPartial, core.EvLevel, core.EvAssistantDelta, core.EvAssistantDelta, core.EvState}
	if got := loopKinds(r.applied); !slices.Equal(got, want) {
		t.Fatalf("applied %v, want %v", got, want)
	}
	if r.applied[1].Level != 0.2 {
		t.Fatalf("collapsed level %v, want the latest", r.applied[1].Level)
	}
	r.p.push(core.Event{Kind: core.EvState})
	if len(r.posted) != 1 {
		t.Fatal("no delivery after the batch ran")
	}
}

func TestPumpDropsOnlyDroppablesPastTheBatchLimit(t *testing.T) {
	r := newLoopPumpRig()
	for range maxBatched {
		r.p.push(core.Event{Kind: core.EvStepStarted})
	}
	r.p.push(core.Event{Kind: core.EvPartial})
	r.p.push(core.Event{Kind: core.EvApprovalRequested})
	r.run()
	if n := len(r.applied); n != maxBatched+1 || r.applied[n-1].Kind != core.EvApprovalRequested {
		t.Fatalf("applied %d, last %v", n, r.applied[len(r.applied)-1].Kind)
	}
	if len(r.fails) != 0 {
		t.Fatal(r.fails)
	}
}

func TestPumpStopsTheHUDOnBacklogInsteadOfDropping(t *testing.T) {
	r := newLoopPumpRig()
	for range maxBacklog + 1 {
		r.p.push(core.Event{Kind: core.EvStepFinished})
	}
	if len(r.fails) != 1 || !errors.Is(r.fails[0], errBacklog) {
		t.Fatalf("fails %v, want the backlog", r.fails)
	}
	r.p.push(core.Event{Kind: core.EvState})
	r.run()
	if len(r.applied) != 0 || len(r.fails) != 1 {
		t.Fatalf("a stopped pump applied %d events and failed %d times", len(r.applied), len(r.fails))
	}
}

func TestPumpPostFailureStopsTheHUDOnce(t *testing.T) {
	r := newLoopPumpRig()
	r.postErr = errQueueClosed
	r.p.push(core.Event{Kind: core.EvState})
	r.p.push(core.Event{Kind: core.EvState})
	if len(r.fails) != 1 || !errors.Is(r.fails[0], errQueueClosed) {
		t.Fatalf("fails %v", r.fails)
	}
}

func TestPumpRunReportsAClosedStreamButNotAStop(t *testing.T) {
	r := newLoopPumpRig()
	ch := make(chan core.Event, 1)
	ch <- core.Event{Kind: core.EvState}
	close(ch)
	r.p.run(ch, make(chan struct{}))
	if r.ended != 1 || len(r.posted) != 1 {
		t.Fatalf("ended %d, posted %d", r.ended, len(r.posted))
	}
	stop := make(chan struct{})
	close(stop)
	r.p.run(make(chan core.Event), stop)
	if r.ended != 1 {
		t.Fatal("a stop was reported as the stream ending")
	}
}

// The pump goroutine and the UI thread run concurrently, for the race detector.
func TestPumpConcurrentDelivery(t *testing.T) {
	q := newUIQueue()
	wake := make(chan struct{}, 1)
	if err := q.attach(func() error {
		select {
		case wake <- struct{}{}:
		default:
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []int
	p := &eventPump{post: q.post, apply: func(ev core.Event) {
		mu.Lock()
		got = append(got, ev.Turn)
		mu.Unlock()
	}, fail: func(err error) { t.Errorf("fail: %v", err) }, ended: func() {}}
	ch := make(chan core.Event)
	stop := make(chan struct{})
	halt := sync.OnceFunc(func() { close(stop) })
	t.Cleanup(halt) // a Fatal below still stops both goroutines
	pumped := make(chan struct{})
	go func() { defer close(pumped); p.run(ch, stop) }()
	thread := make(chan struct{})
	go func() {
		defer close(thread)
		for {
			select {
			case <-wake:
				q.drain()
			case <-stop:
				return
			}
		}
	}()
	const n = 500
	for i := range n {
		select {
		case ch <- core.Event{Kind: core.EvStepStarted, Turn: i}:
		case <-time.After(10 * time.Second):
			t.Fatalf("the pump stopped reading at event %d", i)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		done := len(got) == n
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	halt()
	<-pumped
	<-thread
	q.stop()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != n {
		t.Fatalf("delivered %d of %d", len(got), n)
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("out of order at %d: %d", i, v)
		}
	}
}
