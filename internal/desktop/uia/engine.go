package uia

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

const (
	defaultTimeout   = 8 * time.Second
	defaultOpTimeout = 10 * time.Second
	// maxSetTextBytes bounds what SetText sends to another application.
	maxSetTextBytes = 64 << 10
)

// closeWait bounds how long Close waits for the worker to finish the request it is running:
// UI Automation's own transaction timeout ends a stuck cross-process call well before. Tests
// shorten it.
var closeWait = 15 * time.Second

// errClosed is returned once the backend is closed.
var errClosed = errors.New("uia: UI Automation is closed")

// current is what an element is now, read live for the check before an action.
type current struct {
	pid       int
	ctype     int32
	name      string // bounded like info.name, so the two compare equal when unchanged
	enabled   bool
	offscreen bool
}

// client is UI Automation as the engine uses it. It belongs to the worker thread: every method
// runs there, one at a time.
type client[E comparable] interface {
	tree[E]
	// fromWindow returns the element of a top-level window.
	fromWindow(hwnd uintptr) (E, error)
	current(e E) (current, error)
	// focus, act and setValue have a side effect in another application. Each calls ok
	// immediately before it, after every preparatory call, and does nothing when ok fails: the
	// caller may have given up or the backend closed while an earlier call was stuck.
	focus(e E, ok func() error) error
	// act performs one of the pattern actions info.actions lists.
	act(e E, action string, ok func() error) error
	setValue(e E, text string, ok func() error) error
	ping() error
	// close releases the client's own objects. Elements were released before.
	close()
}

// opener starts UI Automation on the worker thread. It returns the client and the function that
// ends COM on that thread, or an error after cleaning up whatever it started.
type opener[E comparable] func() (client[E], func(), error)

type snapshot[E comparable] struct {
	id      string
	pid     int
	targets []target[E]
}

// outcome is what a request tells the worker after it ran. commit runs on the worker only when
// the caller received err, abort only when the caller gave up first; either may be nil.
type outcome struct {
	err           error
	commit, abort func()
}

// engine runs every UI Automation call on one locked worker thread, one request at a time, so a
// snapshot can never replace the refs between an action's check and its effect. Only the latest
// snapshot's refs are valid. The snapshot state is owned by the worker and touched only there.
type engine[E comparable] struct {
	windows   desktop.Windows
	handle    func(id string) (uintptr, error)
	open      opener[E]
	timeout   time.Duration
	opTimeout time.Duration

	reqs   chan func(client[E])
	quit   chan struct{} // closed by Close
	ready  chan struct{} // closed once the worker's start succeeded or failed
	exited chan struct{} // closed when the worker has released everything and ended

	once     sync.Once
	launched bool  // written inside once
	initErr  error // written before ready closes

	mu     sync.Mutex // guards closed
	closed bool

	// Worker-owned.
	seq uint64
	cur *snapshot[E]
}

func newEngine[E comparable](windows desktop.Windows, handle func(string) (uintptr, error), open opener[E], timeout, opTimeout time.Duration) *engine[E] {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if opTimeout <= 0 {
		opTimeout = defaultOpTimeout
	}
	return &engine[E]{
		windows: windows, handle: handle, open: open, timeout: timeout, opTimeout: opTimeout,
		reqs: make(chan func(client[E])), quit: make(chan struct{}), ready: make(chan struct{}),
		exited: make(chan struct{}),
	}
}

// launch starts the worker. It runs inside once and never waits: a stalled UI Automation start
// must hold no caller past its context and no Close past closeWait.
func (g *engine[E]) launch() {
	g.launched = true
	go g.work()
}

// work is the worker. It owns the client and every element, and releases them all before it ends,
// also when its start completes after Close.
func (g *engine[E]) work() {
	// COM objects created here are used only here. The thread stays locked until the goroutine
	// ends, so it is never reused with a COM apartment set up.
	runtime.LockOSThread()
	defer close(g.exited)
	c, uninit, err := g.open()
	if err == nil && c == nil {
		err = errors.New("uia: UI Automation did not start")
	}
	g.initErr = err
	close(g.ready)
	if err != nil {
		return
	}
	defer uninit()
	defer c.close()
	defer func() {
		if g.cur != nil {
			releaseAll[E](c, g.cur.targets)
			g.cur = nil
		}
	}()
	for {
		// Close wins over a request that arrives at the same moment.
		select {
		case <-g.quit:
			return
		default:
		}
		select {
		case fn := <-g.reqs:
			fn(c)
		case <-g.quit:
			return
		}
	}
}

// ensure starts the worker on first use and waits, within ctx, until UI Automation is up.
func (g *engine[E]) ensure(ctx context.Context) error {
	g.mu.Lock()
	closed := g.closed
	g.mu.Unlock()
	if closed {
		return errClosed
	}
	g.once.Do(g.launch)
	if !g.launched {
		return errClosed // Close ran first
	}
	select {
	case <-g.ready:
		return g.initErr
	case <-ctx.Done():
		return ctx.Err()
	case <-g.quit:
		return errClosed
	}
}

// guard reports whether a request may still have an effect: its caller is waiting and the
// backend is open.
func (g *engine[E]) guard(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-g.quit:
		return errClosed
	default:
		return nil
	}
}

// run executes fn on the worker. fn gets ok, which it checks before any side effect. A request
// whose caller gave up, or that finds the backend closed, does not run fn. The worker hands the
// result over only to a caller still waiting: commit then runs on the worker before any later
// request, and abort runs instead when the caller left first.
func (g *engine[E]) run(ctx context.Context, fn func(c client[E], ok func() error) outcome) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.ensure(ctx); err != nil {
		return err
	}
	ok := func() error { return g.guard(ctx) }
	done := make(chan error) // unbuffered: a send succeeds only when the caller receives it
	req := func(c client[E]) {
		o := outcome{err: ok()}
		if o.err == nil {
			o = fn(c, ok)
		}
		select {
		case done <- o.err:
			if o.commit != nil {
				o.commit()
			}
		case <-ctx.Done():
			if o.abort != nil {
				o.abort()
			}
		}
	}
	select {
	case g.reqs <- req:
	case <-ctx.Done():
		return ctx.Err()
	case <-g.quit:
		return errClosed
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close stops the worker, releasing every element and UI Automation itself. It waits at most
// closeWait for a request or a start in progress; a worker still busy then releases everything
// when it finishes. Later calls fail; Close itself may be called again.
func (g *engine[E]) Close() error {
	g.mu.Lock()
	first := !g.closed
	g.closed = true
	g.mu.Unlock()
	if !first {
		return nil
	}
	close(g.quit)
	g.once.Do(func() {}) // a worker not launched yet never will be
	if !g.launched {
		return nil
	}
	t := time.NewTimer(closeWait)
	defer t.Stop()
	select {
	case <-g.exited:
		return nil
	case <-t.C:
		return fmt.Errorf("uia: UI Automation did not stop within %s; an application may be stuck", closeWait)
	}
}

// Ping starts UI Automation if needed and reads the desktop's root element.
func (g *engine[E]) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	return g.run(ctx, func(c client[E], _ func() error) outcome { return outcome{err: c.ping()} })
}

// Snapshot reads the pruned tree of the focused window (q.PID 0) or of a window of q.PID. A
// cancelled or timed-out read publishes nothing and leaves the previous refs valid.
func (g *engine[E]) Snapshot(ctx context.Context, q desktop.A11yQuery) (desktop.A11ySnapshot, error) {
	if q.PID < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("uia: pid %d is invalid", q.PID)
	}
	if q.MaxNodes < 0 {
		return desktop.A11ySnapshot{}, fmt.Errorf("uia: max nodes %d is invalid", q.MaxNodes)
	}
	limit := defaultMaxNodes
	if q.MaxNodes > 0 {
		limit = min(q.MaxNodes, hardMaxNodes)
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	fail := func(err error) (desktop.A11ySnapshot, error) {
		if parent.Err() != nil {
			return desktop.A11ySnapshot{}, parent.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return desktop.A11ySnapshot{}, fmt.Errorf("uia: reading the accessibility tree timed out after %s; the application may be busy", g.timeout)
		}
		return desktop.A11ySnapshot{}, err
	}
	win, err := g.window(ctx, q.PID)
	if err != nil {
		return fail(err)
	}
	if win.PID <= 0 {
		return fail(fmt.Errorf("uia: the window %q has no process id", win.Title))
	}
	hwnd, err := g.handle(win.ID)
	if err != nil {
		return fail(fmt.Errorf("uia: window %q: %w", win.Title, err))
	}
	if hwnd == 0 {
		return fail(fmt.Errorf("uia: window %q has no handle", win.Title))
	}
	var snap desktop.A11ySnapshot
	err = g.run(ctx, func(c client[E], ok func() error) outcome {
		root, err := c.fromWindow(hwnd)
		if err != nil {
			return outcome{err: fmt.Errorf("uia: reading %q: %w", win.Title, err)}
		}
		// The handle may have been reused since the window list: the element must belong to the
		// process the list named.
		now, err := c.current(root)
		if err != nil {
			c.release(root)
			return outcome{err: fmt.Errorf("uia: reading %q: %w", win.Title, err)}
		}
		if now.pid != win.PID {
			c.release(root)
			return outcome{err: fmt.Errorf("uia: the window %q closed while it was read; try again", win.Title)}
		}
		w := &walker[E]{
			t:         c,
			maxNodes:  limit,
			maxDepth:  defaultMaxDepth,
			maxVisits: defaultVisits,
			filter:    strings.ToLower(strings.TrimSpace(q.Filter)),
			stop:      ok, // a deadline, the caller leaving or Close ends the walk
		}
		rootInfo, err := w.load(root)
		if err != nil {
			c.release(root)
			return outcome{err: fmt.Errorf("uia: reading %q: %w", win.Title, err)}
		}
		w.clip = rootInfo.bounds
		if err := w.visit(root, rootInfo, 0, -1); err != nil {
			releaseAll[E](c, w.targets)
			return outcome{err: err}
		}
		g.seq++
		next := &snapshot[E]{id: "uia-" + strconv.FormatUint(g.seq, 10) + "-" + rand.Text()[:12], pid: win.PID, targets: w.targets}
		snap = desktop.A11ySnapshot{ID: next.id, App: win.AppID, Window: win.Title, PID: win.PID, Nodes: w.out, Truncated: w.truncated}
		return outcome{
			commit: func() {
				old := g.cur
				g.cur = next
				if old != nil {
					releaseAll[E](c, old.targets)
				}
			},
			abort: func() { releaseAll[E](c, next.targets) },
		}
	})
	if err != nil {
		return fail(err)
	}
	return snap, nil
}

// window picks the window to read: the focused one, or for a pid its focused window when it has
// focus and otherwise its first switchable window.
func (g *engine[E]) window(ctx context.Context, pid int) (desktop.Window, error) {
	if g.windows == nil {
		return desktop.Window{}, errors.New("uia: no window source is configured")
	}
	if pid == 0 {
		w, ok, err := g.windows.Focused(ctx)
		if err != nil {
			return desktop.Window{}, fmt.Errorf("uia: finding the focused window: %w", err)
		}
		if !ok {
			return desktop.Window{}, errors.New("uia: no window has focus; focus one or pass a pid")
		}
		return w, nil
	}
	ws, err := g.windows.List(ctx)
	if err != nil {
		return desktop.Window{}, fmt.Errorf("uia: listing windows: %w", err)
	}
	var first *desktop.Window
	for i := range ws {
		if ws[i].PID != pid {
			continue
		}
		if ws[i].Focused {
			return ws[i], nil
		}
		if first == nil {
			first = &ws[i]
		}
	}
	if first == nil {
		return desktop.Window{}, fmt.Errorf("uia: process %d has no window on the desktop", pid)
	}
	return *first, nil
}

func describe(n info) string {
	name := clean(n.name, 60)
	if name == "" {
		return "unnamed " + n.role()
	}
	return fmt.Sprintf("%s %q", n.role(), name)
}

// prepare finds a ref of the latest snapshot and checks, live, that it is still the element the
// snapshot described: same process, control type and name, enabled and on screen. It runs on
// the worker.
func (g *engine[E]) prepare(c client[E], snapshotID string, ref int) (target[E], error) {
	cur := g.cur
	if cur == nil || snapshotID == "" || cur.id != snapshotID {
		return target[E]{}, fmt.Errorf("%w (snapshot %q is not the latest)", desktop.ErrStaleSnapshot, snapshotID)
	}
	if ref < 0 || ref >= len(cur.targets) {
		return target[E]{}, fmt.Errorf("uia: ref %d is outside snapshot %s (valid: 0..%d)", ref, snapshotID, len(cur.targets)-1)
	}
	t := cur.targets[ref]
	now, err := c.current(t.el)
	if err != nil {
		if errors.Is(err, errGone) {
			return t, fmt.Errorf("%w: the %s is gone", desktop.ErrStaleSnapshot, describe(t.info))
		}
		return t, fmt.Errorf("uia: reading the %s: %w", describe(t.info), err)
	}
	if now.pid != cur.pid || now.ctype != t.info.ctype || now.name != t.info.name {
		return t, fmt.Errorf("%w: the %s changed", desktop.ErrStaleSnapshot, describe(t.info))
	}
	if !now.enabled {
		return t, fmt.Errorf("uia: the %s is disabled", describe(t.info))
	}
	if now.offscreen {
		return t, fmt.Errorf("uia: the %s is not on screen", describe(t.info))
	}
	return t, nil
}

// failed turns the error of an action into the one Do and SetText report.
func failed(n info, err error, what string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errGone) {
		return fmt.Errorf("%w: the %s is gone", desktop.ErrStaleSnapshot, describe(n))
	}
	return fmt.Errorf("uia: %s on the %s: %w", what, describe(n), err)
}

// Do performs an action the node advertised ("click", "toggle", "select", "expand", "collapse"),
// matched case-insensitively, or "focus" on a focusable node.
func (g *engine[E]) Do(ctx context.Context, snapshotID string, ref int, action string) error {
	want := strings.ToLower(strings.TrimSpace(action))
	if want == "" {
		return errors.New("uia: action is empty")
	}
	ctx, cancel := context.WithTimeout(ctx, g.opTimeout)
	defer cancel()
	return g.run(ctx, func(c client[E], ok func() error) outcome {
		t, err := g.prepare(c, snapshotID, ref)
		if err != nil {
			return outcome{err: err}
		}
		// The live check may have been slow: the caller may have given up meanwhile.
		if err := ok(); err != nil {
			return outcome{err: err}
		}
		if want == "focus" {
			if !t.info.focusable {
				return outcome{err: fmt.Errorf("uia: the %s cannot take keyboard focus", describe(t.info))}
			}
			return outcome{err: failed(t.info, c.focus(t.el, ok), "focus")}
		}
		if !slices.Contains(t.info.actions(), want) {
			avail := strings.Join(t.info.actions(), ", ")
			if avail == "" {
				avail = "none"
			}
			return outcome{err: fmt.Errorf("uia: action %q is not available on the %s (available: %s)", action, describe(t.info), avail)}
		}
		return outcome{err: failed(t.info, c.act(t.el, want, ok), want)}
	})
}

// SetText replaces an editable node's value through its Value pattern.
func (g *engine[E]) SetText(ctx context.Context, snapshotID string, ref int, text string) error {
	if !utf8.ValidString(text) {
		return errors.New("uia: set text: the text is not valid UTF-8")
	}
	if len(text) > maxSetTextBytes {
		return fmt.Errorf("uia: set text: %d bytes is over the %d limit", len(text), maxSetTextBytes)
	}
	ctx, cancel := context.WithTimeout(ctx, g.opTimeout)
	defer cancel()
	return g.run(ctx, func(c client[E], ok func() error) outcome {
		t, err := g.prepare(c, snapshotID, ref)
		if err != nil {
			return outcome{err: err}
		}
		if err := ok(); err != nil {
			return outcome{err: err}
		}
		if !t.info.editable() {
			return outcome{err: fmt.Errorf("uia: the %s is not editable", describe(t.info))}
		}
		return outcome{err: failed(t.info, c.setValue(t.el, text, ok), "set text")}
	})
}
