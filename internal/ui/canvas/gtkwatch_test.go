package canvas

import "testing"

// fakeSource counts subscriptions and lets the test fire the monitor's signals.
type fakeSource struct {
	subs, unsubs int
	now, later   func()
}

func (f *fakeSource) subscribe(now, later func()) func() {
	f.subs++
	f.now, f.later = now, later
	return func() { f.unsubs++ }
}

// fakeIdle queues coalesced reports until the test runs them.
type fakeIdle struct {
	queued    []func()
	cancelled int
}

func (q *fakeIdle) schedule(fn func()) func() {
	i := len(q.queued)
	q.queued = append(q.queued, fn)
	return func() { q.queued[i] = nil; q.cancelled++ }
}

func (q *fakeIdle) run() {
	fns := q.queued
	q.queued = nil
	for _, fn := range fns {
		if fn != nil {
			fn()
		}
	}
}

func newWatchTest() (*monitorWatch, *fakeIdle, *int) {
	q := &fakeIdle{}
	w := newMonitorWatch(q.schedule)
	n := 0
	w.start(func() { n++ })
	return w, q, &n
}

func TestWatchSubscribesOncePerMonitor(t *testing.T) {
	w, _, _ := newWatchTest()
	a, b := &fakeSource{}, &fakeSource{}
	w.sync([]watchItem{{1, a}})
	w.sync([]watchItem{{1, a}, {2, b}})
	w.sync([]watchItem{{2, b}, {1, a}})
	if a.subs != 1 || b.subs != 1 || a.unsubs+b.unsubs != 0 {
		t.Fatalf("subs a=%d/%d b=%d/%d, want one each and none dropped", a.subs, a.unsubs, b.subs, b.unsubs)
	}
}

func TestWatchDropsMonitorsThatLeave(t *testing.T) {
	w, _, _ := newWatchTest()
	a, b := &fakeSource{}, &fakeSource{}
	w.sync([]watchItem{{1, a}, {2, b}})
	w.sync([]watchItem{{2, b}})
	if a.unsubs != 1 || b.unsubs != 0 {
		t.Fatalf("unsubs a=%d b=%d, want 1 and 0", a.unsubs, b.unsubs)
	}
	// The same object coming back is a fresh subscription, not a leftover.
	w.sync([]watchItem{{1, a}, {2, b}})
	if a.subs != 2 {
		t.Fatalf("a subscribed %d times, want 2 after it returned", a.subs)
	}
}

// A new Go wrapper for the same GObject (same id) must not resubscribe.
func TestWatchKeysOnTheObjectNotTheWrapper(t *testing.T) {
	w, _, _ := newWatchTest()
	first, wrapper := &fakeSource{}, &fakeSource{}
	w.sync([]watchItem{{1, first}})
	w.sync([]watchItem{{1, wrapper}})
	if first.unsubs != 0 || wrapper.subs != 0 {
		t.Fatalf("first unsubs %d, wrapper subs %d, want 0 and 0", first.unsubs, wrapper.subs)
	}
}

func TestWatchReportsRemovalAtOnce(t *testing.T) {
	w, q, n := newWatchTest()
	a := &fakeSource{}
	w.sync([]watchItem{{1, a}})
	a.now()
	if *n != 1 || len(q.queued) != 0 {
		t.Fatalf("reports %d, queued %d, want 1 and 0", *n, len(q.queued))
	}
}

func TestWatchCoalescesNotifyBursts(t *testing.T) {
	w, q, n := newWatchTest()
	a, b := &fakeSource{}, &fakeSource{}
	w.sync([]watchItem{{1, a}, {2, b}})
	a.later()
	a.later()
	b.later()
	if *n != 0 {
		t.Fatalf("reported %d times before idle, want 0", *n)
	}
	q.run()
	if *n != 1 {
		t.Fatalf("reported %d times for one burst, want 1", *n)
	}
	a.later()
	q.run()
	if *n != 2 {
		t.Fatalf("reported %d times after a second burst, want 2", *n)
	}
}

// An immediate report covers a pending coalesced one.
func TestWatchNowSupersedesPendingReport(t *testing.T) {
	w, q, n := newWatchTest()
	a := &fakeSource{}
	w.sync([]watchItem{{1, a}})
	a.later()
	a.now()
	q.run()
	if *n != 1 || q.cancelled != 1 {
		t.Fatalf("reports %d, cancelled %d, want 1 and 1", *n, q.cancelled)
	}
}

func TestWatchSilentBeforeStart(t *testing.T) {
	q := &fakeIdle{}
	w := newMonitorWatch(q.schedule)
	a := &fakeSource{}
	w.sync([]watchItem{{1, a}})
	a.now()
	a.later()
	if len(q.queued) != 0 {
		t.Fatal("a report was queued before start")
	}
}

func TestWatchClose(t *testing.T) {
	w, q, n := newWatchTest()
	a, b := &fakeSource{}, &fakeSource{}
	w.sync([]watchItem{{1, a}, {2, b}})
	a.later()
	w.close()
	w.close()
	if a.unsubs != 1 || b.unsubs != 1 || q.cancelled != 1 {
		t.Fatalf("unsubs a=%d b=%d cancelled %d, want 1 1 1", a.unsubs, b.unsubs, q.cancelled)
	}
	// Late signals and syncs after close do nothing.
	a.now()
	a.later()
	q.run()
	w.sync([]watchItem{{3, &fakeSource{}}})
	if *n != 0 {
		t.Fatalf("reported %d times after close, want 0", *n)
	}
}
