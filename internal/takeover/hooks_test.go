package takeover

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a settable time source shared by the sink and the run loop.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Unix(1_700_000_000, 0)} }

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func drain(s *hookSink) []Kind {
	var out []Kind
	for {
		select {
		case ev := <-s.events:
			out = append(out, ev.Kind)
		default:
			return out
		}
	}
}

func sameKinds(a, b []Kind) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestHookKeyClassification(t *testing.T) {
	const vkA, vkB = 0x41, 0x42
	cases := []struct {
		name string
		msgs [][3]uint32 // wParam, vk, flags
		want []Kind
	}{
		{"press", [][3]uint32{{wmKeyDown, vkA, 0}}, []Kind{Key}},
		{"system key press", [][3]uint32{{wmSysKeyDown, vkA, 0}}, []Kind{Key}},
		{"escape", [][3]uint32{{wmKeyDown, vkEscape, 0}}, []Kind{Escape}},
		{"release adds nothing", [][3]uint32{{wmKeyUp, vkA, llkhfUp}, {wmSysKeyUp, vkB, llkhfUp}}, nil},
		{"auto-repeat adds nothing",
			[][3]uint32{{wmKeyDown, vkA, 0}, {wmKeyDown, vkA, 0}, {wmKeyDown, vkA, 0}}, []Kind{Key}},
		{"escape auto-repeat cancels once",
			[][3]uint32{{wmKeyDown, vkEscape, 0}, {wmKeyDown, vkEscape, 0}}, []Kind{Escape}},
		{"press after release counts again",
			[][3]uint32{{wmKeyDown, vkA, 0}, {wmKeyUp, vkA, llkhfUp}, {wmKeyDown, vkA, 0}}, []Kind{Key, Key}},
		{"up flag releases whatever the message",
			[][3]uint32{{wmKeyDown, vkA, 0}, {wmSysKeyUp, vkA, llkhfUp}, {wmKeyDown, vkA, 0}}, []Kind{Key, Key}},
		{"other keys while one is held",
			[][3]uint32{{wmKeyDown, vkA, 0}, {wmKeyDown, vkB, 0}, {wmKeyDown, vkA, 0}}, []Kind{Key, Key}},
		{"injected press ignored", [][3]uint32{{wmKeyDown, vkA, llkhfInjected}}, nil},
		{"lower-integrity injected press ignored", [][3]uint32{{wmKeyDown, vkA, llkhfLowerILInjected}}, nil},
		{"injected escape ignored", [][3]uint32{{wmKeyDown, vkEscape, llkhfInjected}}, nil},
		{"injected press does not mark the key held",
			[][3]uint32{{wmKeyDown, vkA, llkhfInjected}, {wmKeyDown, vkA, 0}}, []Kind{Key}},
		{"injected release does not release a physical hold",
			[][3]uint32{{wmKeyDown, vkA, 0}, {wmKeyUp, vkA, llkhfUp | llkhfInjected}, {wmKeyDown, vkA, 0}}, []Kind{Key}},
		{"out-of-range key code still counts, untracked",
			[][3]uint32{{wmKeyDown, 0x1_0000, 0}, {wmKeyDown, 0x1_0000, 0}}, []Kind{Key, Key}},
		{"unknown message ignored", [][3]uint32{{0x0102 /* WM_CHAR */, vkA, 0}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newHookSink(newFakeClock().now)
			for _, m := range c.msgs {
				s.key(uintptr(m[0]), m[1], m[2])
			}
			if got := drain(s); !sameKinds(got, c.want) {
				t.Fatalf("events %v, want %v", got, c.want)
			}
		})
	}
}

func TestHookMouseClassification(t *testing.T) {
	cases := []struct {
		name   string
		wParam uintptr
		flags  uint32
		want   []Kind
	}{
		{"move", wmMouseMove, 0, []Kind{Pointer}},
		{"left", wmLButtonDown, 0, []Kind{Click}},
		{"right", wmRButtonDown, 0, []Kind{Click}},
		{"middle", wmMButtonDown, 0, []Kind{Click}},
		{"x button", wmXButtonDown, 0, []Kind{Click}},
		{"wheel", wmMouseWheel, 0, []Kind{Wheel}},
		{"horizontal wheel", wmMouseHWheel, 0, []Kind{Wheel}},
		{"button release", 0x0202 /* WM_LBUTTONUP */, 0, nil},
		{"injected move", wmMouseMove, llmhfInjected, nil},
		{"injected click", wmLButtonDown, llmhfInjected, nil},
		{"lower-integrity injected click", wmLButtonDown, llmhfLowerILInjected, nil},
		{"injected wheel", wmMouseWheel, llmhfInjected | llmhfLowerILInjected, nil},
		{"injected release", 0x0202, llmhfInjected, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newHookSink(newFakeClock().now)
			s.mouse(c.wParam, c.flags)
			if got := drain(s); !sameKinds(got, c.want) {
				t.Fatalf("events %v, want %v", got, c.want)
			}
		})
	}
}

func TestHookSinkCoalescesWithFakeTime(t *testing.T) {
	clk := newFakeClock()
	s := newHookSink(clk.now)
	start := clk.now()
	s.mouse(wmMouseMove, 0)
	clk.advance(hookCoalesce - time.Millisecond)
	s.mouse(wmMouseMove, 0)  // inside the window: dropped
	s.mouse(wmMouseWheel, 0) // the wheel has its own window
	s.mouse(wmLButtonDown, 0)
	clk.advance(time.Millisecond)
	s.mouse(wmMouseMove, 0) // the window has passed
	s.mouse(wmMouseWheel, 0)

	var got []Event
	for len(s.events) > 0 {
		got = append(got, <-s.events)
	}
	want := []Event{
		{Pointer, start},
		{Wheel, start.Add(hookCoalesce - time.Millisecond)},
		{Click, start.Add(hookCoalesce - time.Millisecond)},
		{Pointer, start.Add(hookCoalesce)},
	}
	if len(got) != len(want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	for i := range want {
		if got[i].Kind != want[i].Kind || !got[i].At.Equal(want[i].At) {
			t.Fatalf("event %d is %v, want %v", i, got[i], want[i])
		}
	}
}

func TestHookSinkNeverBlocksAndKeepsEscape(t *testing.T) {
	s := newHookSink(newFakeClock().now)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for vk := uint32(0x41); vk < 0x41+2*hookQueue; vk++ {
			s.key(wmKeyDown, 0x41+vk%26, 0)
			s.key(wmKeyUp, 0x41+vk%26, llkhfUp)
		}
		s.key(wmKeyDown, vkEscape, 0)
		s.key(wmKeyUp, vkEscape, llkhfUp)
		s.key(wmKeyDown, vkEscape, 0) // a second Escape while one is pending is not needed
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the hook blocked on a full queue")
	}
	if len(s.events) != hookQueue || len(s.escape) != 1 {
		t.Fatalf("queue %d escape %d, want a full queue and one pending Escape", len(s.events), len(s.escape))
	}
	if ev := <-s.escape; ev.Kind != Escape {
		t.Fatalf("pending %v, want Escape", ev.Kind)
	}
}

// fakeSession is a scripted hook thread.
type fakeSession struct {
	readyc chan error
	donec  chan struct{}
	once   sync.Once

	mu       sync.Mutex
	stops    int
	stopErrs []error // returned by successive stop calls before one succeeds
	exitStop bool    // a successful stop ends the thread
	stopErr  error   // the thread's err() when a stop ends it (a failed unhook, say)
	loopErr  error
}

func newFakeSession() *fakeSession {
	return &fakeSession{readyc: make(chan error, 1), donec: make(chan struct{}), exitStop: true}
}

func (f *fakeSession) ready() <-chan error   { return f.readyc }
func (f *fakeSession) done() <-chan struct{} { return f.donec }
func (f *fakeSession) err() error            { return f.loopErr }

func (f *fakeSession) stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	if len(f.stopErrs) > 0 {
		err := f.stopErrs[0]
		f.stopErrs = f.stopErrs[1:]
		return err
	}
	if f.exitStop {
		f.exit(f.stopErr)
	}
	return nil
}

func (f *fakeSession) exit(err error) {
	f.once.Do(func() {
		f.loopErr = err
		close(f.donec)
	})
}

func (f *fakeSession) stopCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stops
}

// fakeBackend hands out prepared sessions and records each run's sink.
type fakeBackend struct {
	mu       sync.Mutex
	sessions []*fakeSession
	sinks    chan *hookSink
}

func newFakeBackend(s ...*fakeSession) *fakeBackend {
	return &fakeBackend{sessions: s, sinks: make(chan *hookSink, len(s))}
}

func (b *fakeBackend) start(sink *hookSink) hookSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sessions[0]
	b.sessions = b.sessions[1:]
	b.sinks <- sink
	return s
}

func testRunner(b hookBackend, clk *fakeClock) hookRunner {
	return hookRunner{
		backend:      b,
		now:          clk.now,
		startTimeout: 200 * time.Millisecond,
		stopTimeout:  200 * time.Millisecond,
		stopRetry:    5 * time.Millisecond,
		heartbeat:    5 * time.Millisecond,
		stall:        time.Hour, // the fake clock only moves when a test moves it
	}
}

// reports collects health reports from the run loop.
type reports struct {
	mu  sync.Mutex
	all []Health
}

func (r *reports) add(h Health) {
	r.mu.Lock()
	r.all = append(r.all, h)
	r.mu.Unlock()
}

func (r *reports) snapshot() []Health {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Health(nil), r.all...)
}

func (r *reports) anyHealthy() bool {
	for _, h := range r.snapshot() {
		if h.OK() {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func requireReleased(t *testing.T) {
	t.Helper()
	if s := activeHooks.Load(); s != nil {
		activeHooks.Store(nil)
		t.Fatal("the hooks are still owned after the run")
	}
}

type runResult struct{ err error }

func startRun(h hookRunner, ctx context.Context, emit func(Event), rep *reports) chan runResult {
	out := make(chan runResult, 1)
	go func() { out <- runResult{h.run(ctx, emit, rep.add)} }()
	return out
}

func waitRun(t *testing.T, ch chan runResult) error {
	t.Helper()
	select {
	case r := <-ch:
		return r.err
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return")
		return nil
	}
}

func TestRunHealthyThenCancelReleasesHooks(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	b := newFakeBackend(sess)
	clk := newFakeClock()
	var rep reports
	var mu sync.Mutex
	var got []Kind
	ctx, cancel := context.WithCancel(context.Background())
	ch := startRun(testRunner(b, clk), ctx, func(ev Event) { mu.Lock(); got = append(got, ev.Kind); mu.Unlock() }, &rep)

	sink := nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)
	sink.key(wmKeyDown, 0x41, 0)
	sink.mouse(wmLButtonDown, 0)
	waitFor(t, "two events", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 2 })
	waitFor(t, "a heartbeat", func() bool { return len(rep.snapshot()) >= 3 })
	cancel()
	if err := waitRun(t, ch); !errors.Is(err, context.Canceled) {
		t.Fatalf("run returned %v, want context.Canceled", err)
	}
	if sess.stopCount() == 0 {
		t.Fatal("the hook thread was never asked to stop")
	}
	requireReleased(t)
	if !sameKinds(got, []Kind{Key, Click}) {
		t.Fatalf("events %v", got)
	}
}

func TestRunDeliversEscapeThroughASaturatedQueue(t *testing.T) {
	sess := newFakeSession()
	b := newFakeBackend(sess)
	var rep reports
	first := make(chan Kind, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := startRun(testRunner(b, newFakeClock()), ctx, func(ev Event) {
		select {
		case first <- ev.Kind:
		default:
		}
	}, &rep)

	// Saturate the queue before the loop reads anything, then press Escape.
	sink := nextSink(t, b)
	for i := 0; i < 2*hookQueue; i++ {
		sink.mouse(wmLButtonDown, 0)
	}
	sink.key(wmKeyDown, vkEscape, 0)
	sess.readyc <- nil

	select {
	case k := <-first:
		if k != Escape {
			t.Fatalf("first event %v, want Escape ahead of the backlog", k)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event delivered")
	}
	cancel()
	_ = waitRun(t, ch)
	requireReleased(t)
}

func TestRunStalledStartupNeverReportsHealthy(t *testing.T) {
	sess := newFakeSession() // never ready
	var rep reports
	err := testRunner(newFakeBackend(sess), newFakeClock()).run(context.Background(), func(Event) {}, rep.add)
	if err == nil || !strings.Contains(err.Error(), "didn't start in time") {
		t.Fatalf("run returned %v", err)
	}
	if rep.anyHealthy() {
		t.Fatalf("reports %+v include a healthy one", rep.snapshot())
	}
	r := rep.snapshot()
	if len(r) != 1 || r[0].Fault == "" {
		t.Fatalf("reports %+v, want one fault", r)
	}
	if sess.stopCount() == 0 {
		t.Fatal("the stalled thread was never asked to stop")
	}
	requireReleased(t)
}

func TestRunCancelledDuringStartupStopsTheThread(t *testing.T) {
	sess := newFakeSession()
	ctx, cancel := context.WithCancel(context.Background())
	var rep reports
	b := newFakeBackend(sess)
	ch := startRun(testRunner(b, newFakeClock()), ctx, func(Event) {}, &rep)
	nextSink(t, b)
	cancel()
	if err := waitRun(t, ch); !errors.Is(err, context.Canceled) {
		t.Fatalf("run returned %v", err)
	}
	if rep.anyHealthy() || sess.stopCount() == 0 {
		t.Fatalf("reports %+v stops %d", rep.snapshot(), sess.stopCount())
	}
	requireReleased(t)
}

func TestRunInstallFailureReportsAndReleases(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- errors.New("install mouse hook: access denied")
	sess.exit(nil) // the thread already released what it installed and left
	var rep reports
	err := testRunner(newFakeBackend(sess), newFakeClock()).run(context.Background(), func(Event) {}, rep.add)
	if err == nil || !strings.Contains(err.Error(), "install mouse hook") {
		t.Fatalf("run returned %v", err)
	}
	r := rep.snapshot()
	if len(r) != 1 || r[0].OK() || !strings.Contains(r[0].Fault, "install mouse hook") {
		t.Fatalf("reports %+v", r)
	}
	requireReleased(t)
}

func TestRunHookThreadDeathIsAFault(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	b := newFakeBackend(sess)
	var rep reports
	ch := startRun(testRunner(b, newFakeClock()), context.Background(), func(Event) {}, &rep)
	nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)
	sess.exit(errors.New("read hook messages: invalid handle"))
	err := waitRun(t, ch)
	if err == nil || !strings.Contains(err.Error(), "invalid handle") {
		t.Fatalf("run returned %v", err)
	}
	r := rep.snapshot()
	if last := r[len(r)-1]; last.OK() || !strings.Contains(last.Fault, "hook thread stopped") {
		t.Fatalf("last report %+v", last)
	}
	requireReleased(t)
}

func TestRunStalledLoopStopsReportingHealthy(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	b := newFakeBackend(sess)
	clk := newFakeClock()
	h := testRunner(b, clk)
	h.stall = time.Second
	var rep reports
	ch := startRun(h, context.Background(), func(Event) {}, &rep)
	sink := nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)

	// While the loop pulses, time passing is fine.
	for i := 0; i < 5; i++ {
		clk.advance(400 * time.Millisecond)
		sink.loopAlive()
		n := len(rep.snapshot())
		waitFor(t, "another heartbeat", func() bool { return len(rep.snapshot()) > n+1 })
	}
	select {
	case r := <-ch:
		t.Fatalf("run ended while the loop pulsed: %v", r.err)
	default:
	}

	// Then the loop stops turning.
	clk.advance(2 * time.Second)
	err := waitRun(t, ch)
	if err == nil || !strings.Contains(err.Error(), "stopped responding") {
		t.Fatalf("run returned %v", err)
	}
	r := rep.snapshot()
	if last := r[len(r)-1]; last.OK() || !strings.Contains(last.Fault, "stopped responding") {
		t.Fatalf("last report %+v", last)
	}
	if sess.stopCount() == 0 {
		t.Fatal("the stalled thread was never asked to stop")
	}
	requireReleased(t)
}

func TestRunRetriesAFailedStop(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	sess.stopErrs = []error{errors.New("post failed"), errors.New("post failed")}
	ctx, cancel := context.WithCancel(context.Background())
	b := newFakeBackend(sess)
	var rep reports
	ch := startRun(testRunner(b, newFakeClock()), ctx, func(Event) {}, &rep)
	nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)
	cancel()
	if err := waitRun(t, ch); !errors.Is(err, context.Canceled) || errors.Is(err, errHooksStopTimeout) {
		t.Fatalf("run returned %v, want a clean cancel after retries", err)
	}
	if n := sess.stopCount(); n != 3 {
		t.Fatalf("%d stop calls, want 3", n)
	}
	requireReleased(t)
}

// A thread that outlives the stop timeout keeps the hooks owned: a restart is refused (never
// doubled) until the thread finally exits, then a new run starts normally.
func TestRunLateStopThenRestart(t *testing.T) {
	late := newFakeSession()
	late.readyc <- nil
	late.exitStop = false
	next := newFakeSession()
	next.readyc <- nil
	b := newFakeBackend(late, next)
	h := testRunner(b, newFakeClock())
	h.stopTimeout = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	var rep reports
	ch := startRun(h, ctx, func(Event) {}, &rep)
	nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)
	cancel()
	err := waitRun(t, ch)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, errHooksStopTimeout) {
		t.Fatalf("run returned %v, want cancel and stop timeout", err)
	}

	var busy reports
	err = h.run(context.Background(), func(Event) {}, busy.add)
	if !errors.Is(err, errHooksBusy) {
		t.Fatalf("restart while the old thread lives returned %v", err)
	}
	if r := busy.snapshot(); len(r) != 1 || r[0].OK() {
		t.Fatalf("busy reports %+v", r)
	}

	late.exit(nil)
	waitFor(t, "the late thread to hand the hooks back", func() bool { return activeHooks.Load() == nil })

	ctx2, cancel2 := context.WithCancel(context.Background())
	var rep2 reports
	ch2 := startRun(h, ctx2, func(Event) {}, &rep2)
	nextSink(t, b)
	waitFor(t, "a healthy report after restart", rep2.anyHealthy)
	cancel2()
	if err := waitRun(t, ch2); !errors.Is(err, context.Canceled) {
		t.Fatalf("restarted run returned %v", err)
	}
	requireReleased(t)
}

func TestRunRefusesASecondWatcher(t *testing.T) {
	activeHooks.Store(newHookSink(time.Now))
	defer activeHooks.Store(nil)
	var rep reports
	b := newFakeBackend()
	err := testRunner(b, newFakeClock()).run(context.Background(), func(Event) {}, rep.add)
	if !errors.Is(err, errHooksBusy) || rep.anyHealthy() {
		t.Fatalf("err %v reports %+v, want a refusal", err, rep.snapshot())
	}
	if len(b.sinks) != 0 {
		t.Fatal("a refused run started hooks")
	}
}

// fakeAPI scripts the native setup calls.
type fakeAPI struct {
	failAt string // "keyboard", "mouse" or "pulse"
	failUn string // uninstall/stop that fails
	log    []string
	held   map[uint32]bool // keys the system sees as down
	gone   []uintptr       // handles passed to uninstall, in order
	next   uintptr
}

func (f *fakeAPI) step(name string) (uintptr, error) {
	f.log = append(f.log, "+"+name)
	if f.failAt == name {
		return 0, errors.New(name + " refused")
	}
	f.next++ // distinct for the fake's whole life, as two live handles are
	return f.next, nil
}

func (f *fakeAPI) installKeyboard() (uintptr, error) { return f.step("keyboard") }
func (f *fakeAPI) installMouse() (uintptr, error)    { return f.step("mouse") }
func (f *fakeAPI) startPulse() (uintptr, error)      { return f.step("pulse") }

func (f *fakeAPI) undo(name string) error {
	f.log = append(f.log, "-"+name)
	if f.failUn == name {
		return errors.New(name + " removal failed")
	}
	return nil
}

func (f *fakeAPI) uninstall(name string, h uintptr) error {
	f.gone = append(f.gone, h)
	return f.undo(name)
}
func (f *fakeAPI) stopPulse(uintptr) error { return f.undo("pulse") }
func (f *fakeAPI) keyHeld(vk uint32) bool  { return f.held[vk] }

func TestInstallHooksReleasesPartialSetup(t *testing.T) {
	cases := []struct {
		failAt string
		want   string
	}{
		{"keyboard", "+keyboard"},
		{"mouse", "+keyboard +mouse -keyboard"},
		{"pulse", "+keyboard +mouse +pulse -mouse -keyboard"},
	}
	for _, c := range cases {
		t.Run(c.failAt, func(t *testing.T) {
			api := &fakeAPI{failAt: c.failAt}
			set, err := installHooks(api)
			if err == nil || set != nil || !strings.Contains(err.Error(), c.failAt+" refused") {
				t.Fatalf("set %v err %v", set != nil, err)
			}
			if got := strings.Join(api.log, " "); got != c.want {
				t.Fatalf("calls %q, want %q", got, c.want)
			}
		})
	}
}

func TestInstallHooksReleaseUndoesEverythingAndReportsFailures(t *testing.T) {
	api := &fakeAPI{failUn: "mouse"}
	set, err := installHooks(api)
	if err != nil {
		t.Fatal(err)
	}
	err = set.release()
	if err == nil || !strings.Contains(err.Error(), "mouse removal failed") {
		t.Fatalf("release returned %v", err)
	}
	want := "+keyboard +mouse +pulse -pulse -mouse -keyboard"
	if got := strings.Join(api.log, " "); got != want {
		t.Fatalf("calls %q, want %q (a failed removal must not skip the rest)", got, want)
	}
	if err := set.release(); err != nil {
		t.Fatalf("second release %v, want nothing left to undo", err)
	}
}

func TestInstallHooksPartialReleaseFailureIsReported(t *testing.T) {
	api := &fakeAPI{failAt: "pulse", failUn: "keyboard"}
	_, err := installHooks(api)
	if err == nil || !strings.Contains(err.Error(), "pulse refused") || !strings.Contains(err.Error(), "keyboard removal failed") {
		t.Fatalf("err %v, want both the setup and the cleanup failure", err)
	}
}

// A cleanup failure while the hooks come off must reach the caller: a hook left installed is
// not a clean stop. Cancellation is still recognisable.
func TestRunReportsCleanupFailureOnCancel(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	sess.stopErr = errors.New("remove mouse hook: access denied")
	b := newFakeBackend(sess)
	ctx, cancel := context.WithCancel(context.Background())
	var rep reports
	ch := startRun(testRunner(b, newFakeClock()), ctx, func(Event) {}, &rep)
	nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)
	cancel()
	err := waitRun(t, ch)
	if !errors.Is(err, context.Canceled) || err == nil || !strings.Contains(err.Error(), "remove mouse hook") {
		t.Fatalf("run returned %v, want context.Canceled and the cleanup failure", err)
	}
	requireReleased(t)
}

func TestRunReportsCleanupFailureAfterStalledStart(t *testing.T) {
	sess := newFakeSession() // never ready
	sess.stopErr = errors.New("remove keyboard hook: access denied")
	var rep reports
	err := testRunner(newFakeBackend(sess), newFakeClock()).run(context.Background(), func(Event) {}, rep.add)
	if err == nil || !strings.Contains(err.Error(), "didn't start in time") || !strings.Contains(err.Error(), "remove keyboard hook") {
		t.Fatalf("run returned %v, want the timeout and the cleanup failure", err)
	}
	requireReleased(t)
}

// nextSink waits, bounded, for the backend to start a session.
func nextSink(t *testing.T, b *fakeBackend) *hookSink {
	t.Helper()
	select {
	case s := <-b.sinks:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher never started its hooks")
		return nil
	}
}

// An unexpected thread death reports its cause once, still matchable with errors.Is.
func TestRunHookThreadDeathReportsTheCauseOnce(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	b := newFakeBackend(sess)
	var rep reports
	ch := startRun(testRunner(b, newFakeClock()), context.Background(), func(Event) {}, &rep)
	nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)
	cause := errors.New("remove keyboard hook: invalid handle")
	sess.exit(cause)
	err := waitRun(t, ch)
	if !errors.Is(err, cause) || strings.Count(err.Error(), "invalid handle") != 1 {
		t.Fatalf("run returned %q, want the cause exactly once", err)
	}
	requireReleased(t)
}

// armedSet installs the hooks on a fake and lets the loop see them once, then forgets the calls.
func armedSet(t *testing.T, api *fakeAPI) (*hookSet, *hookSink, *fakeClock) {
	t.Helper()
	clk := newFakeClock()
	sink := newHookSink(clk.now)
	set, err := installHooks(api)
	if err != nil {
		t.Fatal(err)
	}
	set.tick(sink)
	api.log = nil
	return set, sink, clk
}

// idle lets d pass with the loop turning every hookPulse, as the pulse timer makes it.
func idle(set *hookSet, sink *hookSink, clk *fakeClock, d time.Duration) {
	for d > 0 {
		step := min(d, hookPulse)
		clk.advance(step)
		set.tick(sink)
		d -= step
	}
}

func requireCalls(t *testing.T, api *fakeAPI, want string) {
	t.Helper()
	if got := strings.Join(api.log, " "); got != want {
		t.Fatalf("calls %q, want %q", got, want)
	}
	api.log = nil
}

func TestHookSetRearmsWhenDueWithoutAGap(t *testing.T) {
	api := &fakeAPI{}
	set, sink, clk := armedSet(t, api)
	kbd, mouse := set.keyboard, set.mouse

	idle(set, sink, clk, hookRearm-time.Millisecond)
	requireCalls(t, api, "")

	clk.advance(time.Millisecond)
	set.tick(sink)
	// Each new hook is in before the one it replaces comes out.
	requireCalls(t, api, "+keyboard -keyboard +mouse -mouse")
	if len(api.gone) != 2 || api.gone[0] != kbd || api.gone[1] != mouse {
		t.Fatalf("removed %v, want the old handles %d and %d", api.gone, kbd, mouse)
	}
	if set.keyboard == kbd || set.mouse == mouse {
		t.Fatalf("handles %d %d were not replaced", set.keyboard, set.mouse)
	}
	set.tick(sink) // the interval starts again
	requireCalls(t, api, "")

	api.gone, kbd, mouse = nil, set.keyboard, set.mouse
	if err := set.release(); err != nil {
		t.Fatal(err)
	}
	requireCalls(t, api, "-pulse -mouse -keyboard")
	if len(api.gone) != 2 || api.gone[0] != mouse || api.gone[1] != kbd {
		t.Fatalf("shutdown removed %v, want the current handles %d and %d", api.gone, mouse, kbd)
	}
}

// A loop that comes back late may have let a callback time out, so the hooks are replaced at once.
func TestHookSetRearmsAfterALateLoop(t *testing.T) {
	api := &fakeAPI{}
	set, sink, clk := armedSet(t, api)
	idle(set, sink, clk, time.Second)
	requireCalls(t, api, "")
	clk.advance(hookLate)
	set.tick(sink)
	requireCalls(t, api, "")
	clk.advance(hookLate + time.Millisecond)
	set.tick(sink)
	requireCalls(t, api, "+keyboard -keyboard +mouse -mouse")
	idle(set, sink, clk, hookRearm-time.Millisecond) // the period starts again
	requireCalls(t, api, "")
}

// reusingAPI hands out a freed handle again, as Windows may for a hook it removed itself.
type reusingAPI struct{ *fakeAPI }

func (r reusingAPI) installKeyboard() (uintptr, error) {
	r.log = append(r.log, "+keyboard")
	return 1, nil
}

func TestHookSetKeepsANewHookThatReusedTheOldHandle(t *testing.T) {
	api := reusingAPI{&fakeAPI{}}
	set, err := installHooks(api)
	if err != nil {
		t.Fatal(err)
	}
	sink := newHookSink(newFakeClock().now)
	api.log = nil
	sink.rearm.Store(true)
	set.tick(sink)
	requireCalls(t, api.fakeAPI, "+keyboard +mouse -mouse")
	if set.keyboard != 1 {
		t.Fatalf("keyboard handle %d, want 1", set.keyboard)
	}
	if h := sink.health(); !h.OK() {
		t.Fatalf("health %+v", h)
	}
}

func TestHookSetRearmsOnRequest(t *testing.T) {
	api := &fakeAPI{}
	set, sink, _ := armedSet(t, api)
	sink.rearm.Store(true)
	set.tick(sink)
	requireCalls(t, api, "+keyboard -keyboard +mouse -mouse")
	set.tick(sink) // one request, one replacement
	requireCalls(t, api, "")
}

// The message loop itself must renew the hooks, both on request and when due, and not once told to
// quit.
func TestHookPumpRearms(t *testing.T) {
	const swap = "+keyboard -keyboard +mouse -mouse"
	api := &fakeAPI{}
	set, sink, clk := armedSet(t, api)
	quit, n := false, 0
	next := func() (bool, error) {
		n++
		switch n {
		case 1:
			sink.rearm.Store(true)
		case 2:
			requireCalls(t, api, swap)
			clk.advance(hookRearm)
		case 3:
			requireCalls(t, api, swap)
			sink.rearm.Store(true)
			quit = true
		default:
			t.Fatal("the loop went on after quit")
		}
		return true, nil
	}
	if err := set.pump(sink, next, func() bool { return quit }); err != nil {
		t.Fatal(err)
	}
	requireCalls(t, api, "")
	select {
	case <-sink.pulse:
	default:
		t.Fatal("the loop never signalled that it turns")
	}

	broken := errors.New("broken queue")
	if err := set.pump(sink, func() (bool, error) { return false, broken }, func() bool { return false }); !errors.Is(err, broken) {
		t.Fatalf("err = %v, want the queue's", err)
	}
}

func TestHookSetKeepsTheOldHookWhenReplacingFails(t *testing.T) {
	cases := []struct {
		failAt            string
		calls             string
		keyboard, pointer bool
	}{
		{"keyboard", "+keyboard +mouse -mouse", false, true},
		{"mouse", "+keyboard -keyboard +mouse", true, false},
	}
	for _, c := range cases {
		t.Run(c.failAt, func(t *testing.T) {
			api := &fakeAPI{}
			set, sink, clk := armedSet(t, api)
			kept := map[string]*uintptr{"keyboard": &set.keyboard, "mouse": &set.mouse}[c.failAt]
			old := *kept

			api.failAt = c.failAt
			clk.advance(hookRearm)
			set.tick(sink)
			requireCalls(t, api, c.calls)
			if *kept != old {
				t.Fatalf("handle %d, want the old %d kept", *kept, old)
			}
			h := sink.health()
			if h.OK() || !h.Alive || h.Keyboard != c.keyboard || h.Pointer != c.pointer ||
				!strings.Contains(h.Fault, c.failAt+" refused") {
				t.Fatalf("health %+v", h)
			}

			// Retried sooner than the usual interval, then healthy again.
			idle(set, sink, clk, hookRearmRetry-time.Millisecond)
			requireCalls(t, api, "")
			api.failAt = ""
			clk.advance(time.Millisecond)
			set.tick(sink)
			requireCalls(t, api, "+keyboard -keyboard +mouse -mouse")
			if h := sink.health(); !h.OK() {
				t.Fatalf("health %+v after recovery", h)
			}
		})
	}
}

// failingInstalls refuses every new hook while refuse is set.
type failingInstalls struct {
	*fakeAPI
	refuse bool
}

func (f *failingInstalls) installKeyboard() (uintptr, error) {
	if f.refuse {
		return 0, errors.New("keyboard refused")
	}
	return f.fakeAPI.installKeyboard()
}

func (f *failingInstalls) installMouse() (uintptr, error) {
	if f.refuse {
		return 0, errors.New("mouse refused")
	}
	return f.fakeAPI.installMouse()
}

func TestHookSetKeepsBothOldHooksWhenNeitherCanBeReplaced(t *testing.T) {
	api := &failingInstalls{fakeAPI: &fakeAPI{}}
	set, err := installHooks(api)
	if err != nil {
		t.Fatal(err)
	}
	kbd, mouse := set.keyboard, set.mouse
	sink := newHookSink(newFakeClock().now)
	api.log, api.refuse = nil, true
	sink.rearm.Store(true)
	set.tick(sink)
	requireCalls(t, api.fakeAPI, "")
	h := sink.health()
	if h.Keyboard || h.Pointer || !strings.Contains(h.Fault, "keyboard refused") || !strings.Contains(h.Fault, "mouse refused") {
		t.Fatalf("health %+v", h)
	}
	if err := set.release(); err != nil {
		t.Fatal(err)
	}
	if len(api.gone) != 2 || api.gone[0] != mouse || api.gone[1] != kbd {
		t.Fatalf("shutdown removed %v, want the kept handles %d and %d", api.gone, mouse, kbd)
	}
}

// Windows may have removed the old hook already, so failing to remove it is only logged: no
// fault, no second try on a handle that may since have been reused.
func TestHookSetForgetsAnOldHookItCannotRemove(t *testing.T) {
	api := &fakeAPI{}
	set, sink, clk := armedSet(t, api)
	old := set.mouse
	api.failUn = "mouse"
	clk.advance(hookRearm)
	set.tick(sink)
	if h := sink.health(); !h.OK() {
		t.Fatalf("health %+v, want healthy", h)
	}
	if set.mouse == old {
		t.Fatal("the new mouse hook was not kept")
	}
	api.failUn, api.gone = "", nil
	clk.advance(hookRearm)
	set.tick(sink)
	if err := set.release(); err != nil {
		t.Fatal(err)
	}
	for _, h := range api.gone {
		if h == old {
			t.Fatalf("removed %v, which retries the forgotten handle %d", api.gone, old)
		}
	}
}

func TestHookRearmForgetsOnlyReleasedKeys(t *testing.T) {
	const vkA = 0x41
	api := &fakeAPI{held: map[uint32]bool{vkA: true}}
	set, sink, clk := armedSet(t, api)
	// Both go down; Escape's release is lost with the hook, while A stays physically held.
	sink.key(wmKeyDown, vkA, 0)
	sink.key(wmKeyDown, vkEscape, 0)
	drain(sink)
	sink.key(wmKeyDown, vkEscape, 0)
	if got := drain(sink); len(got) != 0 {
		t.Fatalf("events %v before the replacement, want the press taken for auto-repeat", got)
	}
	clk.advance(hookRearm)
	set.tick(sink)
	sink.key(wmKeyDown, vkA, 0) // auto-repeat of the held key
	sink.key(wmKeyDown, vkEscape, 0)
	if got := drain(sink); !sameKinds(got, []Kind{Escape}) {
		t.Fatalf("events %v, want only the new Escape", got)
	}
}

// While an old and a new hook are both in, the sink hears each message twice.
func TestHookOverlapDuplicatesAreHarmless(t *testing.T) {
	s := newHookSink(newFakeClock().now)
	twice := func(fn func()) { fn(); fn() }
	twice(func() { s.key(wmKeyDown, 0x41, 0) })
	twice(func() { s.key(wmKeyUp, 0x41, llkhfUp) })
	twice(func() { s.key(wmKeyDown, vkEscape, 0) })
	twice(func() { s.mouse(wmMouseMove, 0) })
	twice(func() { s.mouse(wmMouseWheel, 0) })
	if got := drain(s); !sameKinds(got, []Kind{Key, Escape, Pointer, Wheel}) {
		t.Fatalf("events %v", got)
	}
	// A click is the one that repeats: it asks an already paused turn to pause.
	twice(func() { s.mouse(wmLButtonDown, 0) })
	if got := drain(s); !sameKinds(got, []Kind{Click, Click}) {
		t.Fatalf("events %v", got)
	}
}

func TestRequestRearmReachesOnlyARunningWatcher(t *testing.T) {
	requireReleased(t)
	requestRearm() // nothing runs: nothing to do
	sink := newHookSink(time.Now)
	activeHooks.Store(sink)
	defer activeHooks.Store(nil)
	if sink.rearm.Load() {
		t.Fatal("an earlier request reached a later watcher")
	}
	requestRearm()
	if !sink.rearm.Load() {
		t.Fatal("the request didn't reach the watcher")
	}
}

func TestRunReportsAFailedReplacementAndRecovery(t *testing.T) {
	sess := newFakeSession()
	sess.readyc <- nil
	b := newFakeBackend(sess)
	var rep reports
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := startRun(testRunner(b, newFakeClock()), ctx, func(Event) {}, &rep)
	sink := nextSink(t, b)
	waitFor(t, "a healthy report", rep.anyHealthy)

	last := func() Health { r := rep.snapshot(); return r[len(r)-1] }
	sink.degraded.Store(&Health{Alive: true, Pointer: true, Fault: "takeover: reinstall keyboard hook: refused"})
	waitFor(t, "the fault", func() bool { return !last().OK() && last().Fault != "" })
	sink.degraded.Store(nil)
	waitFor(t, "recovery", func() bool { return last().OK() })

	select {
	case r := <-ch:
		t.Fatalf("run ended on a failed replacement: %v", r.err)
	default:
	}
	cancel()
	_ = waitRun(t, ch)
	requireReleased(t)
}
