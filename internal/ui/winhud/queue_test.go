package winhud

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

// queueWakes counts wake signals and can be made to fail.
type queueWakes struct {
	mu  sync.Mutex
	n   int
	err error
}

func (w *queueWakes) wake() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return w.err
	}
	w.n++
	return nil
}

func (w *queueWakes) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.n
}

func TestQueueRunsInOrderWithOneWakePerBatch(t *testing.T) {
	q, w := newUIQueue(), &queueWakes{}
	if err := q.attach(w.wake); err != nil {
		t.Fatal(err)
	}
	var got []int
	for i := range 5 {
		if err := q.post(func() { got = append(got, i) }); err != nil {
			t.Fatal(err)
		}
	}
	if w.count() != 1 {
		t.Fatalf("%d wakes for one batch", w.count())
	}
	q.drain()
	if !slices.Equal(got, []int{0, 1, 2, 3, 4}) {
		t.Fatalf("ran %v", got)
	}
	if err := q.post(func() {}); err != nil || w.count() != 2 {
		t.Fatalf("post after a drain: %v, %d wakes", err, w.count())
	}
}

func TestQueueHoldsWorkUntilTheThreadAttaches(t *testing.T) {
	q, w := newUIQueue(), &queueWakes{}
	ran := 0
	if err := q.post(func() { ran++ }); err != nil {
		t.Fatal(err)
	}
	if err := q.attach(w.wake); err != nil || w.count() != 1 {
		t.Fatalf("attach: %v, %d wakes", err, w.count())
	}
	if err := q.attach(w.wake); err == nil {
		t.Fatal("attached twice")
	}
	q.drain()
	if ran != 1 {
		t.Fatalf("ran %d times", ran)
	}
}

func TestQueueFailedWakeNeverRunsAndRetries(t *testing.T) {
	q, w := newUIQueue(), &queueWakes{err: errors.New("no event")}
	if err := q.attach(w.wake); err != nil {
		t.Fatal(err)
	}
	ran := 0
	if err := q.post(func() { ran++ }); err == nil {
		t.Fatal("a failed wake reported success")
	}
	w.mu.Lock()
	w.err = nil
	w.mu.Unlock()
	if err := q.post(func() { ran += 10 }); err != nil {
		t.Fatal(err)
	}
	q.drain()
	if ran != 10 {
		t.Fatalf("ran %d: the failed post ran or the retry did not", ran)
	}
}

func TestQueuePostsDuringADrainRunInTheNextPass(t *testing.T) {
	q, w := newUIQueue(), &queueWakes{}
	if err := q.attach(w.wake); err != nil {
		t.Fatal(err)
	}
	var got []string
	q.post(func() {
		got = append(got, "a")
		q.post(func() { got = append(got, "c") })
	})
	q.post(func() { got = append(got, "b") })
	q.drain()
	if !slices.Equal(got, []string{"a", "b"}) || w.count() != 2 {
		t.Fatalf("first pass ran %v with %d wakes", got, w.count())
	}
	q.drain()
	if !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("second pass ran %v", got)
	}
}

func TestQueueStopDropsWorkClosesDoneAndRefuses(t *testing.T) {
	q, w := newUIQueue(), &queueWakes{}
	if err := q.attach(w.wake); err != nil {
		t.Fatal(err)
	}
	ran := 0
	q.post(func() { ran++; q.stop() })
	q.post(func() { ran++ })
	q.drain()
	if ran != 1 {
		t.Fatalf("%d functions ran across a stop", ran)
	}
	select {
	case <-q.done():
	default:
		t.Fatal("done not closed")
	}
	if err := q.post(func() {}); !errors.Is(err, errQueueClosed) {
		t.Fatalf("post after stop: %v", err)
	}
	q.stop() // idempotent
	q.drain()
}

func TestQueueRefusesNilAndOverflow(t *testing.T) {
	q := newUIQueue()
	if err := q.post(nil); err == nil {
		t.Fatal("posted nil")
	}
	for range maxQueued {
		if err := q.post(func() {}); err != nil {
			t.Fatal(err)
		}
	}
	if err := q.post(func() {}); !errors.Is(err, errQueueFull) {
		t.Fatalf("overflow: %v", err)
	}
}

// Concurrent posters and a draining thread, for the race detector: every successful post runs
// exactly once, in each poster's order, and a waiter on a dropped post is woken by done.
func TestQueueConcurrentPostersAndStop(t *testing.T) {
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
	const posters, each = 4, 200
	var mu sync.Mutex
	seen := make([][]int, posters)
	var wg sync.WaitGroup
	for p := range posters {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				ran := make(chan struct{})
				if err := q.post(func() {
					mu.Lock()
					seen[p] = append(seen[p], i)
					mu.Unlock()
					close(ran)
				}); err != nil {
					t.Errorf("post: %v", err)
					return
				}
				select {
				case <-ran:
				case <-q.done():
					return
				case <-time.After(10 * time.Second):
					t.Errorf("poster %d: post %d never ran", p, i)
					return
				}
			}
		}()
	}
	stop := make(chan struct{})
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
	// Bounded: a stuck queue fails the test instead of hanging it; stopping the queue releases
	// every waiting poster through done.
	posted := make(chan struct{})
	go func() { wg.Wait(); close(posted) }()
	select {
	case <-posted:
	case <-time.After(15 * time.Second):
		t.Error("posters did not finish")
	}
	close(stop)
	<-thread
	q.stop()
	<-posted
	for p, s := range seen {
		if len(s) != each {
			t.Fatalf("poster %d ran %d of %d", p, len(s), each)
		}
		for i, v := range s {
			if v != i {
				t.Fatalf("poster %d out of order at %d: %v", p, i, v)
			}
		}
	}
}
