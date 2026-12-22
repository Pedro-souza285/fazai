package main

// Daemon core tests: the real wiring (buildCore, registerCtl, the tools.* methods, a real IPC
// server on a private socket and the real MCP proxy) over fake desktop services, a fake takeover
// watcher, a fake Hex dictation and an in-process fake Claude session. daemon_core_vertical_test.go
// swaps the in-process Claude for a fake `claude` process driving the real `fazai mcp` child.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	_ "image/png"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/core"
	fakedesk "github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/hexapi"
	"github.com/nathabonfim59/fazai/internal/ipc"
	"github.com/nathabonfim59/fazai/internal/mcp"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/takeover"
)

const waitFor = 10 * time.Second

// ---- fake takeover watcher ----

type fakeWatcher struct {
	events chan takeover.Event
	// behave replaces the default healthy loop for run n (1-based).
	behave func(n int, ctx context.Context, report func(takeover.Health)) error

	mu     sync.Mutex
	runs   int
	active atomic.Int32
}

func newFakeWatcher() *fakeWatcher { return &fakeWatcher{events: make(chan takeover.Event, 16)} }

func (w *fakeWatcher) Run(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error {
	w.mu.Lock()
	w.runs++
	n := w.runs
	w.mu.Unlock()
	w.active.Add(1)
	defer w.active.Add(-1)
	if w.behave != nil {
		return w.behave(n, ctx, report)
	}
	return w.healthy(ctx, emit, report)
}

func (w *fakeWatcher) healthy(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error {
	ok := takeover.Health{Alive: true, Keyboard: true, Pointer: true}
	report(ok)
	t := time.NewTicker(40 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			report(ok)
		case ev := <-w.events:
			emit(ev)
		}
	}
}

func (w *fakeWatcher) runCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.runs
}

// ---- fake Hex dictation ----

type fakeDictation struct {
	partials   chan hexapi.Partial
	levels     chan hexapi.Level
	transcript string
	finished   atomic.Int32
	cancelled  atomic.Int32
}

func (d *fakeDictation) Partials(ctx context.Context, fn func(hexapi.Partial)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case p := <-d.partials:
			fn(p)
		}
	}
}

func (d *fakeDictation) Levels(ctx context.Context, fn func(hexapi.Level)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case l := <-d.levels:
			fn(l)
		}
	}
}

func (d *fakeDictation) HeartbeatErr() <-chan error { return nil }

func (d *fakeDictation) Finish(context.Context) (hexapi.Result, error) {
	d.finished.Add(1)
	return hexapi.Result{Transcript: d.transcript}, nil
}

func (d *fakeDictation) Cancel(context.Context) error { d.cancelled.Add(1); return nil }

type fakeVoice struct {
	mu    sync.Mutex
	dicts []*fakeDictation
	text  string
}

func (v *fakeVoice) start(context.Context, string) (orchestrator.Dictation, error) {
	d := &fakeDictation{partials: make(chan hexapi.Partial), levels: make(chan hexapi.Level), transcript: v.text}
	v.mu.Lock()
	v.dicts = append(v.dicts, d)
	v.mu.Unlock()
	return d, nil
}

func (v *fakeVoice) last() *fakeDictation {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.dicts) == 0 {
		return nil
	}
	return v.dicts[len(v.dicts)-1]
}

// ---- fake in-process Claude ----

// claudeScript is one turn of the fake model. It may call tools through the real MCP proxy.
type claudeScript func(ctx context.Context, s *fakeSession, text string, fn func(agent.Event)) error

type fakeClaude struct {
	script    claudeScript
	toolNames func() []string

	mu       sync.Mutex
	sessions []*fakeSession
}

func (f *fakeClaude) New(_ context.Context, opts agent.Options) (orchestrator.AgentSession, error) {
	s := &fakeSession{opts: opts, done: make(chan struct{}), fc: f}
	f.mu.Lock()
	f.sessions = append(f.sessions, s)
	f.mu.Unlock()
	return s, nil
}

func (f *fakeClaude) last() *fakeSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sessions) == 0 {
		return nil
	}
	return f.sessions[len(f.sessions)-1]
}

type fakeSession struct {
	opts   agent.Options
	fc     *fakeClaude
	done   chan struct{}
	once   sync.Once
	inited atomic.Bool
	closes atomic.Int32
}

func (s *fakeSession) Turn(ctx context.Context, text string, fn func(agent.Event)) (agent.Result, error) {
	if s.inited.CompareAndSwap(false, true) {
		var names []string
		for _, n := range s.fc.toolNames() {
			names = append(names, "mcp__fazai__"+n)
		}
		if err := s.opts.OnInit(agent.Init{Tools: names, Capabilities: []string{"fazai"}}); err != nil {
			_ = s.Close()
			return agent.Result{}, agent.ErrClosed
		}
	}
	err := s.fc.script(ctx, s, text, fn)
	if ctx.Err() != nil {
		return agent.Result{Cancelled: true}, nil
	}
	return agent.Result{}, err
}

func (s *fakeSession) Done() <-chan struct{} { return s.done }

func (s *fakeSession) Spent() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *fakeSession) Close() error {
	s.closes.Add(1)
	s.once.Do(func() { close(s.done) })
	return nil
}

// ---- harness ----

type harness struct {
	t       *testing.T
	core    *daemonCore
	ctl     core.Controller
	screen  *fakedesk.Screen
	input   *fakedesk.Input
	watcher *fakeWatcher
	voice   *fakeVoice
	claude  *fakeClaude
	client  *ipc.Client
	sock    string

	cancel   context.CancelFunc
	runErr   chan error
	closeNow func() // idempotent full teardown
}

type harnessOpts struct {
	settings *core.Settings
	script   claudeScript
	// mod adjusts the deps before the core is built; sock is the daemon's private socket.
	mod func(d *coreDeps, sock string)
	// startUnhealthy skips waiting for the first healthy takeover report.
	startUnhealthy bool
}

func newHarness(t *testing.T, o harnessOpts) *harness {
	t.Helper()
	// A short path in a fresh run dir: AF_UNIX paths are limited to ~100 bytes and t.TempDir can
	// exceed that.
	sock := testSocket(t)

	h := &harness{
		t: t, screen: &fakedesk.Screen{}, input: &fakedesk.Input{}, watcher: newFakeWatcher(),
		voice: &fakeVoice{}, sock: sock, runErr: make(chan error, 1),
	}
	h.claude = &fakeClaude{script: o.script, toolNames: func() []string {
		var names []string
		for _, tl := range h.core.ctl.ListTools() {
			names = append(names, tl.Name)
		}
		return names
	}}
	settings := core.DefaultSettings()
	if o.settings != nil {
		settings = *o.settings
	}
	deps := coreDeps{
		Settings: settings,
		Screen:   h.screen,
		Input:    h.input,
		Windows:  fakedesk.NewWindows(),
		Voice:    h.voice.start,
		NewAgent: h.claude.New,
		Watcher:  h.watcher,
		Timing: orchestrator.Timing{
			TakeoverStale: 5 * time.Second, HealthTick: 50 * time.Millisecond,
			CleanupTimeout: 2 * time.Second, CloseTimeout: 5 * time.Second,
		},
		WatcherRetry: 30 * time.Millisecond, FaultEvery: 20 * time.Millisecond, CloseTimeout: 5 * time.Second,
	}
	if o.mod != nil {
		o.mod(&deps, sock)
	}

	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	c, err := buildCore(ctx, deps)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	h.core, h.ctl = c, c.Controller()

	srv := &ipc.Server{}
	registerCtl(srv, h.ctl, &headlessUI{})
	c.Register(srv)
	if err := srv.Listen(sock); err != nil {
		cancel()
		t.Fatal(err)
	}
	serveDone := make(chan struct{})
	go func() { defer close(serveDone); _ = srv.Serve(ctx) }()
	go func() { h.runErr <- c.Run(ctx) }()

	client, err := ipc.Dial(ctx, sock)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	h.client = client

	var once sync.Once
	h.closeNow = func() {
		once.Do(func() {
			_ = client.Close()
			if err := c.Close(); err != nil {
				t.Errorf("core.Close: %v", err)
			}
			select {
			case err := <-h.runErr:
				if err != nil {
					t.Errorf("core.Run: %v", err)
				}
			case <-time.After(waitFor):
				t.Errorf("core.Run did not return after Close")
			}
			cancel()
			select {
			case <-serveDone:
			case <-time.After(waitFor):
				t.Errorf("ipc server did not stop")
			}
			if n := h.watcher.active.Load(); n != 0 {
				t.Errorf("%d watcher run(s) still active after Close", n)
			}
		})
	}
	t.Cleanup(h.closeNow)
	if !o.startUnhealthy {
		h.waitFor("takeover healthy", func() bool { return h.ctl.Status().Health.Takeover == "" })
	}
	return h
}

func (h *harness) waitFor(what string, cond func() bool) {
	h.t.Helper()
	deadline := time.Now().Add(waitFor)
	for !cond() {
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *harness) call(method string, params, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), waitFor)
	defer cancel()
	return h.client.Call(ctx, method, params, out)
}

func (h *harness) mustCall(method string, params, out any) {
	h.t.Helper()
	if err := h.call(method, params, out); err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
}

// ---- event collection ----

type collector struct {
	t    *testing.T
	ch   <-chan core.Event
	stop func()
	seen []core.Event
}

func (h *harness) subscribe() *collector {
	ch, stop := h.ctl.Subscribe()
	h.t.Cleanup(stop)
	return &collector{t: h.t, ch: ch, stop: stop}
}

// until reads events (recording all) until one satisfies pred.
func (c *collector) until(what string, pred func(core.Event) bool) core.Event {
	c.t.Helper()
	timeout := time.After(waitFor)
	for {
		select {
		case ev := <-c.ch:
			c.seen = append(c.seen, ev)
			if pred(ev) {
				return ev
			}
		case <-timeout:
			c.t.Fatalf("timed out waiting for %s; saw %s", what, kinds(c.seen))
		}
	}
}

func (c *collector) untilKind(k core.EventKind) core.Event {
	c.t.Helper()
	return c.until(string(k), func(e core.Event) bool { return e.Kind == k })
}

func (c *collector) untilState(s core.State) core.Event {
	c.t.Helper()
	return c.until("state "+string(s), func(e core.Event) bool { return e.Kind == core.EvState && e.State == s })
}

func kinds(evs []core.Event) string {
	var b strings.Builder
	for _, e := range evs {
		b.WriteString(string(e.Kind))
		if e.Kind == core.EvState {
			b.WriteString("(" + string(e.State) + ")")
		}
		b.WriteString(" ")
	}
	return b.String()
}

// inOrder reports whether the wanted event matchers occur in evs in that order (gaps allowed).
func inOrder(evs []core.Event, want ...func(core.Event) bool) (int, bool) {
	i := 0
	for _, e := range evs {
		if i < len(want) && want[i](e) {
			i++
		}
	}
	return i, i == len(want)
}

func ofKind(k core.EventKind) func(core.Event) bool {
	return func(e core.Event) bool { return e.Kind == k }
}

func inState(s core.State) func(core.Event) bool {
	return func(e core.Event) bool { return e.Kind == core.EvState && e.State == s }
}

func (c *collector) wantOrder(want ...func(core.Event) bool) {
	c.t.Helper()
	if n, ok := inOrder(c.seen, want...); !ok {
		c.t.Fatalf("event grammar broken at matcher %d; saw %s", n, kinds(c.seen))
	}
}

// ---- script helpers ----

// shotInfo is what the fake model learns from a screenshot result, decoded in memory only.
type shotInfo struct {
	mime          string
	width, height int
	text          string
}

func decodeShot(res mcp.CallResult) (shotInfo, error) {
	var si shotInfo
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			si.text += c.Text
		case "image":
			raw, err := base64.StdEncoding.DecodeString(c.Data)
			if err != nil {
				return si, err
			}
			m, format, err := image.Decode(bytes.NewReader(raw))
			if err != nil {
				return si, err
			}
			if format != "png" {
				return si, errors.New("image data is " + format + ", not png")
			}
			si.mime, si.width, si.height = c.MimeType, m.Bounds().Dx(), m.Bounds().Dy()
		}
	}
	return si, nil
}

func (h *harness) ask(text string) {
	h.t.Helper()
	h.mustCall("ctl.ask", map[string]string{"Text": text}, nil)
}

func (h *harness) status() map[string]any {
	h.t.Helper()
	var st map[string]any
	h.mustCall("ctl.status", nil, &st)
	return st
}

// rearmingWatcher is a watcher that can renew its watch, as the Windows one does.
type rearmingWatcher struct {
	*fakeWatcher
	rearms atomic.Int32
}

func (w *rearmingWatcher) Rearm() { w.rearms.Add(1) }

func TestTurnStartRearmsTheWatcher(t *testing.T) {
	var w *rearmingWatcher
	h := newHarness(t, harnessOpts{script: replyScript("ok"), startUnhealthy: true, mod: func(d *coreDeps, _ string) {
		w = &rearmingWatcher{fakeWatcher: d.Watcher.(*fakeWatcher)}
		d.Watcher = w
	}})
	h.waitFor("takeover healthy", func() bool { return h.ctl.Status().Health.Takeover == "" })
	if n := w.rearms.Load(); n != 0 {
		t.Fatalf("%d rearms before any turn", n)
	}
	h.ctl.Submit("hello")
	h.waitFor("a rearm as the turn starts", func() bool { return w.rearms.Load() == 1 })
}
