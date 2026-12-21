package uia

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
)

// fakeClient is a client over a fakeTree. It records side effects and can stall chosen calls
// until the test releases them.
type fakeClient struct {
	*fakeTree
	roots map[uintptr]int // hwnd -> root element
	pids  map[int]int     // element -> process; default the window's
	now   map[int]current // live overrides of current()
	gone  map[int]bool

	mu           sync.Mutex
	effects      []string
	closed       bool
	stallCurrent map[int]chan struct{} // current(e) waits for the channel to close
	stallFrom    chan struct{}         // fromWindow waits for it to close
	enteredCur   chan int              // current(e) reports it started, when non-nil
	stallEffect  chan struct{}         // focus/act/setValue wait for it before checking ok
	enteredEff   chan string           // they report they started, when non-nil
	pid          int
}

func newClient(f *fakeTree, pid int) *fakeClient {
	return &fakeClient{fakeTree: f, roots: map[uintptr]int{}, pids: map[int]int{}, now: map[int]current{},
		gone: map[int]bool{}, stallCurrent: map[int]chan struct{}{}, pid: pid}
}

func (c *fakeClient) fromWindow(hwnd uintptr) (int, error) {
	c.mu.Lock()
	stall := c.stallFrom
	c.mu.Unlock()
	if stall != nil {
		<-stall
	}
	r, ok := c.roots[hwnd]
	if !ok {
		return 0, errors.New("no element")
	}
	c.fakeTree.mu.Lock()
	c.live[r]++
	c.fakeTree.mu.Unlock()
	return r, nil
}

func (c *fakeClient) current(e int) (current, error) {
	c.mu.Lock()
	stall := c.stallCurrent[e]
	entered := c.enteredCur
	c.mu.Unlock()
	if entered != nil {
		entered <- e
	}
	if stall != nil {
		<-stall
	}
	if c.gone[e] {
		return current{}, fmt.Errorf("fake: %w", errGone)
	}
	if n, ok := c.now[e]; ok {
		return n, nil
	}
	n := c.infos[e]
	pid := c.pid
	if p, ok := c.pids[e]; ok {
		pid = p
	}
	return current{pid: pid, ctype: n.ctype, name: n.name, enabled: n.enabled, offscreen: n.offscreen}, nil
}

func (c *fakeClient) record(s string) {
	c.mu.Lock()
	c.effects = append(c.effects, s)
	c.mu.Unlock()
}

// effect models a side-effecting call: its preparatory work (pattern acquisition) may stall,
// then it checks ok as the client contract requires, then it acts.
func (c *fakeClient) effect(what string, ok func() error) error {
	c.mu.Lock()
	stall, entered := c.stallEffect, c.enteredEff
	c.mu.Unlock()
	if entered != nil {
		entered <- what
	}
	if stall != nil {
		<-stall
	}
	if err := ok(); err != nil {
		return err
	}
	c.record(what)
	return nil
}

func (c *fakeClient) focus(e int, ok func() error) error {
	return c.effect(fmt.Sprintf("focus %d", e), ok)
}

func (c *fakeClient) act(e int, action string, ok func() error) error {
	return c.effect(fmt.Sprintf("%s %d", action, e), ok)
}

func (c *fakeClient) setValue(e int, text string, ok func() error) error {
	return c.effect(fmt.Sprintf("set %d %q", e, text), ok)
}

func (c *fakeClient) ping() error { return nil }

func (c *fakeClient) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
}

func (c *fakeClient) sideEffects() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.effects...)
}

// rig is an engine over a fakeClient with a small form in the focused window.
type rig struct {
	t       *testing.T
	f       *fakeTree
	c       *fakeClient
	g       *engine[int]
	opens   int
	uninits int
	mu      sync.Mutex
}

const formPID = 4242

func newRig(t *testing.T) *rig {
	t.Helper()
	f := newFake()
	f.infos[1] = info{ctype: ctWindow, name: "Form", enabled: true, bounds: desktop.Rect{W: 800, H: 600}}
	f.add(1, 2, button("Send"))
	f.add(1, 3, info{ctype: ctEdit, name: "To", enabled: true, focusable: true, valuePattern: true})
	f.values[3] = "ana@example.com"
	f.add(1, 4, info{ctype: ctText, name: "Status", enabled: true})
	f.add(1, 5, info{ctype: ctCheckBox, name: "Copy", enabled: true, toggle: true, toggleState: toggleOff, expandState: noState})
	c := newClient(f, formPID)
	c.roots[0x10] = 1
	r := &rig{t: t, f: f, c: c}
	wins := &fake.Windows{Items: []desktop.Window{{ID: "w:16", AppID: "mail.exe", Title: "Form", PID: formPID, Focused: true}}}
	handle := func(id string) (uintptr, error) {
		if id != "w:16" {
			return 0, errors.New("bad id")
		}
		return 0x10, nil
	}
	open := func() (client[int], func(), error) {
		r.mu.Lock()
		r.opens++
		r.mu.Unlock()
		return c, func() { r.mu.Lock(); r.uninits++; r.mu.Unlock() }, nil
	}
	r.g = newEngine[int](wins, handle, open, 2*time.Second, 2*time.Second)
	t.Cleanup(func() { r.g.Close() })
	return r
}

func (r *rig) snap() desktop.A11ySnapshot {
	r.t.Helper()
	s, err := r.g.Snapshot(context.Background(), desktop.A11yQuery{})
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func refOf(t *testing.T, s desktop.A11ySnapshot, name string) int {
	t.Helper()
	for _, n := range s.Nodes {
		if n.Name == name {
			return n.Ref
		}
	}
	t.Fatalf("no %q in %+v", name, s.Nodes)
	return -1
}

// sync waits until the worker finished everything queued before it.
func (r *rig) sync() {
	r.t.Helper()
	if err := r.g.Ping(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

func TestSnapshotAndActions(t *testing.T) {
	r := newRig(t)
	s := r.snap()
	if s.App != "mail.exe" || s.Window != "Form" || s.PID != formPID || len(s.Nodes) != 5 || !strings.HasPrefix(s.ID, "uia-1-") {
		t.Fatalf("snapshot %+v", s)
	}
	if v := s.Nodes[refOf(t, s, "To")].Value; v != "ana@example.com" {
		t.Errorf("entry value %q", v)
	}
	ctx := context.Background()
	if err := r.g.Do(ctx, s.ID, refOf(t, s, "Send"), " Click "); err != nil {
		t.Fatal(err)
	}
	if err := r.g.Do(ctx, s.ID, refOf(t, s, "Copy"), "toggle"); err != nil {
		t.Fatal(err)
	}
	if err := r.g.Do(ctx, s.ID, refOf(t, s, "To"), "focus"); err != nil {
		t.Fatal(err)
	}
	if err := r.g.SetText(ctx, s.ID, refOf(t, s, "To"), "olá"); err != nil {
		t.Fatal(err)
	}
	want := []string{"click 2", "toggle 5", "focus 3", `set 3 "olá"`}
	if got := r.c.sideEffects(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("effects %q, want %q", got, want)
	}

	// Refused before any side effect.
	for _, tc := range []struct {
		name, action string
		want         string
	}{
		{"Send", "expand", "not available"},
		{"Status", "focus", "cannot take keyboard focus"},
		{"Status", "click", "available: none"},
		{"Send", "", "empty"},
	} {
		err := r.g.Do(ctx, s.ID, refOf(t, s, tc.name), tc.action)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Do %s %q = %v, want %q", tc.name, tc.action, err, tc.want)
		}
	}
	if err := r.g.SetText(ctx, s.ID, refOf(t, s, "Send"), "x"); err == nil || !strings.Contains(err.Error(), "not editable") {
		t.Errorf("SetText on a button = %v", err)
	}
	if err := r.g.SetText(ctx, s.ID, refOf(t, s, "To"), "a\xffb"); err == nil {
		t.Error("invalid UTF-8 was sent")
	}
	if err := r.g.SetText(ctx, s.ID, refOf(t, s, "To"), strings.Repeat("x", maxSetTextBytes+1)); err == nil {
		t.Error("an oversized text was sent")
	}
	if err := r.g.Do(ctx, s.ID, 99, "click"); err == nil || errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("out of range ref = %v", err)
	}
	if err := r.g.Do(ctx, s.ID, -1, "click"); err == nil {
		t.Error("negative ref accepted")
	}
	if got := len(r.c.sideEffects()); got != 4 {
		t.Errorf("%d side effects after refusals, want 4", got)
	}
}

func TestStaleSnapshotsAndChangedElements(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	old := r.snap()
	cur := r.snap()
	if err := r.g.Do(ctx, old.ID, 1, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("older snapshot: %v, want ErrStaleSnapshot", err)
	}
	if err := r.g.Do(ctx, "", 1, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("empty id: %v", err)
	}
	if err := r.g.Do(ctx, "uia-9-nope", 1, "click"); !errors.Is(err, desktop.ErrStaleSnapshot) {
		t.Errorf("unknown id: %v", err)
	}
	// The older snapshot's elements were released when the newer one was published.
	r.sync()
	for e, n := range r.f.held() {
		if n != 1 {
			t.Errorf("element %d held %d times with one snapshot live", e, n)
		}
	}

	send := refOf(t, cur, "Send")
	for _, tc := range []struct {
		name  string
		setup func()
		stale bool
		want  string
	}{
		{"renamed", func() { r.c.now[2] = current{pid: formPID, ctype: ctButton, name: "Delete", enabled: true} }, true, "changed"},
		{"retyped", func() { r.c.now[2] = current{pid: formPID, ctype: ctHyperlink, name: "Send", enabled: true} }, true, "changed"},
		{"other process", func() { r.c.now[2] = current{pid: 7, ctype: ctButton, name: "Send", enabled: true} }, true, "changed"},
		{"gone", func() { r.c.gone[2] = true }, true, "gone"},
		{"disabled", func() { r.c.now[2] = current{pid: formPID, ctype: ctButton, name: "Send"} }, false, "disabled"},
		{"offscreen", func() {
			r.c.now[2] = current{pid: formPID, ctype: ctButton, name: "Send", enabled: true, offscreen: true}
		}, false, "not on screen"},
	} {
		r.sync() // the worker is idle: the maps are the test's to change
		delete(r.c.now, 2)
		delete(r.c.gone, 2)
		tc.setup()
		err := r.g.Do(ctx, cur.ID, send, "click")
		if err == nil || errors.Is(err, desktop.ErrStaleSnapshot) != tc.stale || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want stale=%v %q", tc.name, err, tc.stale, tc.want)
		}
	}
	if got := r.c.sideEffects(); len(got) != 0 {
		t.Errorf("side effects on a changed element: %q", got)
	}
}

func TestSnapshotWindowChoice(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.g.Snapshot(ctx, desktop.A11yQuery{PID: -1}); err == nil {
		t.Error("negative pid accepted")
	}
	if _, err := r.g.Snapshot(ctx, desktop.A11yQuery{MaxNodes: -1}); err == nil {
		t.Error("negative max nodes accepted")
	}
	if _, err := r.g.Snapshot(ctx, desktop.A11yQuery{PID: 99}); err == nil || !strings.Contains(err.Error(), "no window") {
		t.Errorf("pid without a window: %v", err)
	}
	s, err := r.g.Snapshot(ctx, desktop.A11yQuery{PID: formPID, MaxNodes: 2, Filter: "SEND"})
	if err != nil || len(s.Nodes) != 2 || s.Nodes[1].Name != "Send" {
		t.Errorf("pid snapshot %+v %v", s, err)
	}
	// A handle reused by another process between the list and the read is refused.
	r.sync()
	r.c.pids[1] = 9999
	if _, err := r.g.Snapshot(ctx, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "closed while") {
		t.Errorf("reused handle: %v", err)
	}
	r.sync()
	if h := r.f.held(); len(h) != 2 { // the previous snapshot's two nodes
		t.Errorf("held %v after a refused read", h)
	}

	none := newEngine[int](&fake.Windows{}, nil, nil, 0, 0)
	if _, err := none.Snapshot(ctx, desktop.A11yQuery{}); err == nil || !strings.Contains(err.Error(), "no window has focus") {
		t.Errorf("no focus: %v", err)
	}
	nosrc := newEngine[int](nil, nil, nil, 0, 0)
	if _, err := nosrc.Snapshot(ctx, desktop.A11yQuery{}); err == nil {
		t.Error("no window source accepted")
	}
}

func TestOpenFailureIsReported(t *testing.T) {
	boom := errors.New("no UI Automation here")
	g := newEngine[int](fake.NewWindows(), nil, func() (client[int], func(), error) { return nil, nil, boom }, 0, 0)
	if err := g.Ping(context.Background()); !errors.Is(err, boom) {
		t.Errorf("Ping = %v", err)
	}
	if err := g.Ping(context.Background()); !errors.Is(err, boom) {
		t.Errorf("second Ping = %v", err)
	}
	if err := g.Close(); err != nil {
		t.Errorf("Close = %v", err)
	}
}

func TestCloseReleasesEverything(t *testing.T) {
	r := newRig(t)
	s := r.snap()
	if err := r.g.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.g.exited:
	default:
		t.Fatal("the worker is still running after Close")
	}
	if h := r.f.held(); len(h) != 0 {
		t.Errorf("elements held after Close: %v", h)
	}
	r.mu.Lock()
	opens, uninits := r.opens, r.uninits
	r.mu.Unlock()
	if !r.c.closed || opens != 1 || uninits != 1 {
		t.Errorf("client closed %v, opens %d, uninits %d", r.c.closed, opens, uninits)
	}
	if err := r.g.Do(context.Background(), s.ID, 1, "click"); !errors.Is(err, errClosed) {
		t.Errorf("Do after Close = %v", err)
	}
	if _, err := r.g.Snapshot(context.Background(), desktop.A11yQuery{}); !errors.Is(err, errClosed) {
		t.Errorf("Snapshot after Close = %v", err)
	}
	if err := r.g.Close(); err != nil {
		t.Errorf("second Close = %v", err)
	}

	// Closed before first use: UI Automation never starts.
	opened := false
	g := newEngine[int](fake.NewWindows(), nil, func() (client[int], func(), error) { opened = true; return nil, nil, errors.New("x") }, 0, 0)
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if err := g.Ping(context.Background()); !errors.Is(err, errClosed) || opened {
		t.Errorf("Ping after Close = %v, opened %v", err, opened)
	}
}

// within waits a bounded time for a value from ch.
func within[T any](t *testing.T, ch chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

// gate is a channel a test closes to let a stalled call go on. It is closed at cleanup too, so a
// failing test never leaves the worker stuck.
func gate(t *testing.T) (chan struct{}, func()) {
	ch := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(open)
	return ch, open
}

// stalledOpen returns an opener that reports it started, blocks until release closes, then opens
// c; uninit records that COM was ended.
func stalledOpen(c client[int], started chan<- struct{}, release <-chan struct{}, uninit *bool, mu *sync.Mutex) opener[int] {
	return func() (client[int], func(), error) {
		started <- struct{}{}
		<-release
		return c, func() { mu.Lock(); *uninit = true; mu.Unlock() }, nil
	}
}

// TestPingHonorsContextWhileStartStalls: a stuck COM start must not hold the caller past its
// context.
func TestPingHonorsContextWhileStartStalls(t *testing.T) {
	release, open := gate(t)
	started := make(chan struct{}, 1)
	var mu sync.Mutex
	uninit := false
	c := newClient(newFake(), 1)
	g := newEngine[int](fake.NewWindows(), nil, stalledOpen(c, started, release, &uninit, &mu), time.Second, time.Second)
	t.Cleanup(func() { open(); g.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- g.Ping(ctx) }()
	within(t, started, "the start")
	cancel()
	if err := within(t, errc, "Ping to give up"); !errors.Is(err, context.Canceled) {
		t.Errorf("Ping = %v, want cancellation", err)
	}
}

// TestCloseDoesNotHangOnStalledStart: Close gives up after closeWait while the start is stuck, and
// a start that completes later cleans up after itself and ends the worker.
func TestCloseDoesNotHangOnStalledStart(t *testing.T) {
	defer func(d time.Duration) { closeWait = d }(closeWait)
	closeWait = 50 * time.Millisecond
	release, open := gate(t)
	started := make(chan struct{}, 1)
	var mu sync.Mutex
	uninit := false
	c := newClient(newFake(), 1)
	g := newEngine[int](fake.NewWindows(), nil, stalledOpen(c, started, release, &uninit, &mu), time.Second, time.Second)

	pinged := make(chan error, 1)
	go func() { pinged <- g.Ping(context.Background()) }()
	within(t, started, "the start")

	closed := make(chan error, 1)
	go func() { closed <- g.Close() }()
	if err := within(t, closed, "Close"); err == nil {
		t.Error("Close reported success while the start was stuck")
	}
	if err := within(t, pinged, "Ping to see Close"); !errors.Is(err, errClosed) {
		t.Errorf("Ping = %v, want errClosed", err)
	}

	open() // the start completes after Close
	within(t, g.exited, "the worker to end after a late start")
	mu.Lock()
	defer mu.Unlock()
	if !c.closed || !uninit {
		t.Errorf("late start left client closed=%v uninit=%v", c.closed, uninit)
	}
}

// stall makes the live check of element el wait for the returned gate, and returns a channel
// that reports when the worker is inside it.
func (r *rig) stall(el int) (chan int, func()) {
	release, open := gate(r.t)
	entered := make(chan int, 1)
	r.c.mu.Lock()
	r.c.stallCurrent[el] = release
	r.c.enteredCur = entered
	r.c.mu.Unlock()
	return entered, func() {
		r.c.mu.Lock()
		r.c.enteredCur = nil
		r.c.mu.Unlock()
		open()
	}
}

// stallEffects makes every side-effecting call wait, before its ok check, for the returned gate.
func (r *rig) stallEffects() (chan string, func()) {
	release, open := gate(r.t)
	entered := make(chan string, 1)
	r.c.mu.Lock()
	r.c.stallEffect = release
	r.c.enteredEff = entered
	r.c.mu.Unlock()
	return entered, open
}

// effectCall starts one of the three side-effecting calls on the To entry or the Send button.
func effectCall(r *rig, ctx context.Context, s desktop.A11ySnapshot, kind string) (chan error, int) {
	ref, el := refOf(r.t, s, "Send"), 2
	if kind != "click" {
		ref, el = refOf(r.t, s, "To"), 3
	}
	errc := make(chan error, 1)
	go func() {
		if kind == "set" {
			errc <- r.g.SetText(ctx, s.ID, ref, "late")
		} else {
			errc <- r.g.Do(ctx, s.ID, ref, kind)
		}
	}()
	return errc, el
}

// TestNoSideEffectAfterCancel: an action stalled in its live check, or in the client's
// preparation (pattern acquisition), until the caller's context ends must not act once it resumes.
func TestNoSideEffectAfterCancel(t *testing.T) {
	for _, where := range []string{"check", "prepare"} {
		for _, kind := range []string{"click", "focus", "set"} {
			t.Run(where+"/"+kind, func(t *testing.T) {
				r := newRig(t)
				s := r.snap()
				el := 2
				if kind != "click" {
					el = 3
				}
				var resume func()
				var wait func()
				if where == "check" {
					entered, open := r.stall(el)
					resume, wait = open, func() { within(t, entered, "the live check") }
				} else {
					entered, open := r.stallEffects()
					resume, wait = open, func() { within(t, entered, "the client call") }
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				errc, _ := effectCall(r, ctx, s, kind)
				wait()
				cancel() // the user took over
				if err := within(t, errc, "the caller to give up"); !errors.Is(err, context.Canceled) {
					t.Errorf("caller got %v, want cancellation", err)
				}
				resume()
				r.sync()
				if got := r.c.sideEffects(); len(got) != 0 {
					t.Errorf("side effects after cancellation: %q", got)
				}
			})
		}
	}
}

// TestNoSideEffectAfterClose: Close during a stalled live check or client call stops the action,
// reports it to a caller that is still waiting, and releases everything.
func TestNoSideEffectAfterClose(t *testing.T) {
	for _, where := range []string{"check", "prepare"} {
		t.Run(where, func(t *testing.T) {
			r := newRig(t)
			s := r.snap()
			var resume func()
			var wait func()
			if where == "check" {
				entered, open := r.stall(2)
				resume, wait = open, func() { within(t, entered, "the live check") }
			} else {
				entered, open := r.stallEffects()
				resume, wait = open, func() { within(t, entered, "the client call") }
			}
			errc, _ := effectCall(r, context.Background(), s, "click")
			wait()
			closed := make(chan error, 1)
			go func() { closed <- r.g.Close() }()
			within(t, r.g.quit, "Close to signal the worker")
			resume()
			if err := within(t, closed, "Close"); err != nil {
				t.Errorf("Close = %v", err)
			}
			if err := within(t, errc, "the action to end"); !errors.Is(err, errClosed) {
				t.Errorf("action after Close = %v, want errClosed", err)
			}
			if got := r.c.sideEffects(); len(got) != 0 {
				t.Errorf("side effects after Close: %q", got)
			}
			if h := r.f.held(); len(h) != 0 {
				t.Errorf("elements held after Close: %v", h)
			}
		})
	}
}

// TestCancelledSnapshotPublishesNothing: a snapshot cancelled mid-read releases what it read and
// leaves the previous refs valid.
func TestCancelledSnapshotPublishesNothing(t *testing.T) {
	r := newRig(t)
	first := r.snap()
	send := refOf(t, first, "Send")
	entered, resume := r.stall(1) // the root's process check
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		_, err := r.g.Snapshot(ctx, desktop.A11yQuery{})
		errc <- err
	}()
	within(t, entered, "the root check")
	cancel()
	if err := within(t, errc, "Snapshot to give up"); !errors.Is(err, context.Canceled) {
		t.Errorf("Snapshot = %v, want cancellation", err)
	}
	resume()
	r.sync()
	if h := r.f.held(); len(h) != len(first.Nodes) {
		t.Errorf("held %v, want only the first snapshot's %d nodes", h, len(first.Nodes))
	}
	if err := r.g.Do(context.Background(), first.ID, send, "click"); err != nil {
		t.Errorf("the previous snapshot was invalidated: %v", err)
	}
}
