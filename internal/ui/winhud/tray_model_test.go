package winhud

import (
	"bytes"
	"errors"
	"log"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// trayCtl records the tray's controller calls. Its state and settings change under the tray, and
// hooks (set before the tray acts) run inside a call, unlocked.
type trayCtl struct {
	*fake.Controller
	onStatus func()
	onUpdate func()

	mu        sync.Mutex
	state     core.State
	settings  core.Settings
	updateErr error
	calls     []string
	updates   []core.Settings
	running   int
	overlaps  int
}

func (c *trayCtl) record(call string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, call)
}

func (c *trayCtl) Listen()          { c.record("listen") }
func (c *trayCtl) StopListening()   { c.record("stop-listening") }
func (c *trayCtl) CancelListening() { c.record("cancel-listening") }
func (c *trayCtl) Cancel()          { c.record("cancel") }
func (c *trayCtl) Pause()           { c.record("pause") }
func (c *trayCtl) Resume()          { c.record("resume") }
func (c *trayCtl) NewConversation() { c.record("new-conversation") }

func (c *trayCtl) Status() core.Status {
	if c.onStatus != nil {
		c.onStatus()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return core.Status{State: c.state, Settings: c.settings}
}

func (c *trayCtl) Settings() core.Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

func (c *trayCtl) UpdateSettings(s core.Settings) error {
	c.mu.Lock()
	c.running++
	if c.running > 1 {
		c.overlaps++
	}
	c.mu.Unlock()
	if c.onUpdate != nil {
		c.onUpdate()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running--
	c.updates = append(c.updates, s)
	if c.updateErr != nil {
		return c.updateErr
	}
	c.settings = s
	return nil
}

func (c *trayCtl) setState(s core.State) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state = s
}

func (c *trayCtl) setSettings(s core.Settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settings = s
}

func (c *trayCtl) refuse(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updateErr = err
}

func (c *trayCtl) log() (calls []string, updates []core.Settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls), slices.Clone(c.updates)
}

// trayGate is the guard state the shell reads from the overlay.
type trayGate struct {
	onRead func() // set before the tray acts; runs unlocked

	mu    sync.Mutex
	gen   uint64
	held  bool
	reads int
}

func (g *trayGate) read() (uint64, bool) {
	if g.onRead != nil {
		g.onRead()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads++
	return g.gen, !g.held
}

func (g *trayGate) readCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads
}

func (g *trayGate) guard(on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gen++
	g.held = on
}

type trayRig struct {
	m       *trayModel
	ctl     *trayCtl
	gate    *trayGate
	refused chan error
}

// close and idle bound the model's own unbounded joins, so a stuck worker ends the test. Call
// them on the test's goroutine.
func (r *trayRig) close(t testing.TB) {
	t.Helper()
	r.join(t, r.m.close, "close")
}

// idle waits for the save worker to finish without stopping the tray.
func (r *trayRig) idle(t testing.TB) {
	t.Helper()
	r.join(t, r.m.calls.Wait, "the save worker")
}

func (r *trayRig) join(t testing.TB, wait func(), what string) {
	t.Helper()
	trayWait(t, trayGo(wait), what)
}

func newTrayRig(t testing.TB, state core.State, approvals core.ApprovalMode) *trayRig {
	t.Helper()
	s := core.DefaultSettings()
	s.Approvals = approvals
	r := &trayRig{ctl: &trayCtl{Controller: fake.New(), state: state, settings: s}, gate: &trayGate{gen: 1}, refused: make(chan error, 8)}
	m, err := newTrayModel(trayModelDeps{
		Ctl: r.ctl, Quit: func() { r.ctl.record("quit") }, Gate: r.gate.read,
		Refused: func(err error) { r.refused <- err },
		Open:    func() { r.ctl.record("open-window") },
	}, core.Status{State: state, Settings: s})
	if err != nil {
		t.Fatalf("newTrayModel: %v", err)
	}
	r.m = m
	t.Cleanup(func() { r.close(t) })
	return r
}

func (r *trayRig) open(t testing.TB) trayMenu {
	t.Helper()
	menu, ok := r.m.open()
	if !ok {
		t.Fatal("the menu did not open")
	}
	return menu
}

func (r *trayRig) wantCalls(t testing.TB, want ...string) {
	t.Helper()
	calls, updates := r.ctl.log()
	if !slices.Equal(calls, want) || len(updates) != 0 {
		t.Fatalf("calls = %v, settings writes = %d, want %v and none", calls, len(updates), want)
	}
}

// trayGo runs fn on its own goroutine and returns a channel closed when it ends.
func trayGo(fn func()) <-chan struct{} {
	done := make(chan struct{})
	go func() { defer close(done); fn() }()
	return done
}

// trayBlock holds a callback until release closes, for longer than any wait of the test, so a
// failed test never leaves it blocked for good.
func trayBlock(release <-chan struct{}) {
	select {
	case <-release:
	case <-time.After(10 * time.Second):
	}
}

func trayWait(t testing.TB, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

var trayStates = []core.State{
	core.StateIdle, core.StateListening, core.StateTranscribing, core.StateThinking, core.StateActing,
	core.StateWaiting, core.StatePaused, core.StateDone, core.StateError, "", "unrecognized",
}

func TestTrayModelNeedsItsDependencies(t *testing.T) {
	full := trayModelDeps{Ctl: fake.New(), Quit: func() {}, Gate: (&trayGate{}).read, Refused: func(error) {},
		Open: func() {}}
	for name, drop := range map[string]func(*trayModelDeps){
		"controller": func(d *trayModelDeps) { d.Ctl = nil },
		"quit":       func(d *trayModelDeps) { d.Quit = nil },
		"gate":       func(d *trayModelDeps) { d.Gate = nil },
		"refused":    func(d *trayModelDeps) { d.Refused = nil },
		"open":       func(d *trayModelDeps) { d.Open = nil },
	} {
		d := full
		drop(&d)
		if _, err := newTrayModel(d, core.Status{}); err == nil {
			t.Errorf("no error without a %s", name)
		}
	}
}

func TestTrayMenuIsTheLinuxMenuWithoutTheTextEntry(t *testing.T) {
	order := []tray.Action{tray.Talk, tray.NewConversation, tray.Open, tray.ToggleYolo, tray.PauseResume, tray.Quit}
	for _, state := range trayStates {
		for _, mode := range []core.ApprovalMode{core.ApproveConsequential, core.ApproveEverything, core.ApproveNothing, core.ApproveYolo} {
			r := newTrayRig(t, state, mode)
			linux := map[tray.Action]tray.Item{}
			for _, it := range (tray.Snapshot{State: state, Yolo: mode == core.ApproveYolo}).Items() {
				linux[it.Action] = it
			}
			got := r.open(t).items
			if len(got) != len(order) {
				t.Fatalf("%q %s: items = %+v, want %d", state, mode, got, len(order))
			}
			for i, a := range order {
				if got[i] != linux[a] {
					t.Errorf("%q %s: item %d = %+v, want %+v", state, mode, i, got[i], linux[a])
				}
			}
		}
	}
}

// TestTrayEveryActionInEveryState states the Linux host's dispatch: what each action calls in
// each state, "" for nothing.
func TestTrayEveryActionInEveryState(t *testing.T) {
	talk := map[core.State]string{
		core.StateIdle: "listen", core.StateDone: "listen", core.StateError: "listen", core.StateListening: "stop-listening",
	}
	pause := map[core.State]string{
		core.StateThinking: "pause", core.StateActing: "pause", core.StatePaused: "resume",
	}
	for _, state := range trayStates {
		for id, call := range map[uint32]string{
			uint32(tray.Talk):            talk[state],
			uint32(tray.NewConversation): "new-conversation",
			uint32(tray.PauseResume):     pause[state],
			uint32(tray.Quit):            "quit",
			uint32(tray.TypeRequest):     "",
			uint32(tray.Open):            "open-window",
			0:                            "",
			99:                           "",
			1<<32 - 1:                    "",
		} {
			r := newTrayRig(t, state, core.ApproveConsequential)
			var want []string
			if call != "" {
				want = []string{call}
			}
			if got := r.m.choose(r.open(t), id); got != (call != "") {
				t.Errorf("%q: choose(%d) = %v, want %v", state, id, got, call != "")
			}
			r.close(t)
			r.wantCalls(t, want...)
		}

		r := newTrayRig(t, state, core.ApproveConsequential)
		if !r.m.choose(r.open(t), uint32(tray.ToggleYolo)) {
			t.Errorf("%q: Yolo mode refused", state)
		}
		r.close(t)
		if calls, updates := r.ctl.log(); len(calls) != 0 || len(updates) != 1 || updates[0].Approvals != core.ApproveYolo {
			t.Errorf("%q: Yolo mode made calls %v and writes %+v, want one write turning it on", state, calls, updates)
		}
	}
}

func TestTrayStaleChoiceFollowsTheCurrentState(t *testing.T) {
	for _, tc := range []struct {
		name       string
		shown, now core.State
		action     tray.Action
		want       []string
	}{
		{"talk became disabled", core.StateIdle, core.StateThinking, tray.Talk, nil},
		{"pause became disabled", core.StateActing, core.StateDone, tray.PauseResume, nil},
		{"talk was shown disabled", core.StateThinking, core.StateIdle, tray.Talk, nil},
		{"pause was shown disabled", core.StateIdle, core.StateActing, tray.PauseResume, nil},
		{"state became unknown", core.StateIdle, "unrecognized", tray.Talk, nil},
		{"talk now stops", core.StateIdle, core.StateListening, tray.Talk, []string{"stop-listening"}},
		{"stop now talks", core.StateListening, core.StateDone, tray.Talk, []string{"listen"}},
		{"pause now resumes", core.StateActing, core.StatePaused, tray.PauseResume, []string{"resume"}},
		{"resume now pauses", core.StatePaused, core.StateThinking, tray.PauseResume, []string{"pause"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTrayRig(t, tc.shown, core.ApproveConsequential)
			menu := r.open(t)
			r.ctl.setState(tc.now)
			if got := r.m.choose(menu, uint32(tc.action)); got != (tc.want != nil) {
				t.Errorf("choose = %v, want %v", got, tc.want != nil)
			}
			r.wantCalls(t, tc.want...)
		})
	}
}

func TestTrayMenuIsVoid(t *testing.T) {
	for name, void := range map[string]func(*testing.T, *trayRig, trayMenu) trayMenu{
		"after a choice": func(t *testing.T, r *trayRig, m trayMenu) trayMenu {
			r.m.choose(m, 0)
			return m
		},
		"after dismissal": func(_ *testing.T, r *trayRig, m trayMenu) trayMenu { r.m.dismiss(); return m },
		"when superseded": func(t *testing.T, r *trayRig, m trayMenu) trayMenu { r.open(t); return m },
		"after a new snapshot": func(_ *testing.T, r *trayRig, m trayMenu) trayMenu {
			r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: true})
			return m
		},
		"during a guard": func(_ *testing.T, r *trayRig, m trayMenu) trayMenu { r.gate.guard(true); return m },
		"after a guard": func(_ *testing.T, r *trayRig, m trayMenu) trayMenu {
			r.gate.guard(true)
			r.gate.guard(false)
			return m
		},
		"after stop":        func(_ *testing.T, r *trayRig, m trayMenu) trayMenu { r.m.stop(); return m },
		"after close":       func(t *testing.T, r *trayRig, m trayMenu) trayMenu { r.close(t); return m },
		"when never opened": func(_ *testing.T, _ *trayRig, m trayMenu) trayMenu { return trayMenu{items: m.items, gate: m.gate} },
	} {
		t.Run(name, func(t *testing.T) {
			for _, a := range []tray.Action{tray.Talk, tray.NewConversation, tray.ToggleYolo, tray.Quit} {
				r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
				if r.m.choose(void(t, r, r.open(t)), uint32(a)) {
					t.Errorf("action %d ran from a void menu", a)
				}
				r.close(t)
				r.wantCalls(t)
			}
		})
	}
}

func TestTrayUnchangedSnapshotKeepsTheMenu(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	menu := r.open(t)
	if r.m.setSnapshot(tray.Snapshot{State: core.StateIdle}) {
		t.Error("an equal snapshot counted as a change")
	}
	if !r.m.choose(menu, uint32(tray.Talk)) {
		t.Error("an equal snapshot voided the menu")
	}
	r.wantCalls(t, "listen")
}

func TestTrayDoesNotOpenGuardedOrStopped(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	r.gate.guard(true)
	if _, ok := r.m.open(); ok {
		t.Error("the menu opened during a guard")
	}
	r.gate.guard(false)
	r.open(t)
	r.m.stop()
	if _, ok := r.m.open(); ok {
		t.Error("the menu opened after stop")
	}
	if r.m.setSnapshot(tray.Snapshot{State: core.StateActing}) {
		t.Error("a stopped tray asked for a redraw")
	}
}

func TestTrayGateIsNotReadAfterClose(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	menu := r.open(t)
	r.close(t)
	before := r.gate.readCount()
	if _, ok := r.m.open(); ok {
		t.Error("the menu opened after close")
	}
	if r.m.choose(menu, uint32(tray.Talk)) {
		t.Error("a choice ran after close")
	}
	if got := r.gate.readCount(); got != before {
		t.Errorf("the gate was read %d times after close", got-before)
	}
}

func TestTrayCloseJoinsABlockedGate(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	entered, release := make(chan struct{}, 2), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	r.gate.onRead = func() { entered <- struct{}{}; trayBlock(release) }

	var opened bool // written by the opener, read after it ends
	opener := trayGo(func() { _, opened = r.m.open() })
	trayWait(t, entered, "the gate read")
	closed := trayGo(r.m.close)
	select {
	case <-closed:
		t.Fatal("close returned while the gate was being read")
	case <-time.After(20 * time.Millisecond):
	}
	// Refusing new work never waits for the gate.
	trayWait(t, trayGo(r.m.stop), "stop")
	unblock()
	trayWait(t, closed, "close")
	trayWait(t, opener, "open")
	if opened {
		t.Error("the menu opened on a stopped tray")
	}
	r.wantCalls(t)
}

// Each hook lands inside the controller read, where a slower check would miss it.
func TestTrayChangeWhileReadingTheController(t *testing.T) {
	for name, change := range map[string]func(*trayRig){
		"snapshot": func(r *trayRig) { r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: true}) },
		"dismiss":  func(r *trayRig) { r.m.dismiss() },
		"stop":     func(r *trayRig) { r.m.stop() },
		"guard":    func(r *trayRig) { r.gate.guard(true) },
		"cycle":    func(r *trayRig) { r.gate.guard(true); r.gate.guard(false) },
		"another open": func(r *trayRig) {
			r.ctl.onStatus = nil
			r.open(t)
		},
	} {
		r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
		r.ctl.onStatus = func() { change(r) }
		if _, ok := r.m.open(); ok {
			t.Errorf("%s: the menu opened with items already out of date", name)
		}
	}
	for name, change := range map[string]func(*trayRig){
		"guard":    func(r *trayRig) { r.gate.guard(true) },
		"cycle":    func(r *trayRig) { r.gate.guard(true); r.gate.guard(false) },
		"stop":     func(r *trayRig) { r.m.stop() },
		"snapshot": func(r *trayRig) { r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: true}) },
		"dismiss":  func(r *trayRig) { r.m.dismiss() },
		"another open": func(r *trayRig) {
			r.ctl.onStatus = nil
			r.open(t)
		},
	} {
		for _, a := range []tray.Action{tray.Talk, tray.ToggleYolo, tray.Quit} {
			r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
			menu := r.open(t)
			r.ctl.onStatus = func() { change(r) }
			if r.m.choose(menu, uint32(a)) {
				t.Errorf("%s: action %d ran", name, a)
			}
			r.close(t)
			r.wantCalls(t)
		}
	}
}

func TestTrayYoloChangesOnlyApprovals(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	menu := r.open(t)
	// Saved elsewhere after the menu opened: the toggle keeps every other field.
	base := core.Settings{
		Agent: core.AgentCodex, Model: "provider/model", Effort: "high", Approvals: core.ApproveEverything,
		ContinueWithin: 9 * time.Minute, Language: "pt-BR", HUDEdge: "bottom", SpeakReplies: true,
	}
	r.ctl.setSettings(base)
	on, off := base, base
	on.Approvals, off.Approvals = core.ApproveYolo, core.ApproveConsequential

	if !r.m.choose(menu, uint32(tray.ToggleYolo)) {
		t.Fatal("Yolo mode refused")
	}
	r.idle(t)
	if got := r.ctl.Settings(); got != on {
		t.Fatalf("settings after turning on = %+v, want %+v", got, on)
	}
	if r.m.snapshot().Yolo {
		t.Error("the icon showed Yolo before the HUD reported the change")
	}
	if !r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: true}) || !r.m.snapshot().Yolo {
		t.Error("the icon did not follow the reported change")
	}
	if !r.m.choose(r.open(t), uint32(tray.ToggleYolo)) {
		t.Fatal("Yolo mode refused")
	}
	r.idle(t)
	if got := r.ctl.Settings(); got != off {
		t.Fatalf("settings after turning off = %+v, want %+v", got, off)
	}
}

func TestTrayYoloRefusalIsLoggedAndNotShown(t *testing.T) {
	var out bytes.Buffer
	// SetDefault also points the log package at the new handler, so both are put back.
	old, w, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() {
		slog.SetDefault(old)
		log.SetOutput(w)
		log.SetFlags(flags)
	})

	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	refusal := errors.New("settings are locked")
	r.ctl.refuse(refusal)
	r.m.choose(r.open(t), uint32(tray.ToggleYolo))
	r.idle(t)
	select {
	case err := <-r.refused:
		if err != refusal {
			t.Errorf("Refused got %v, want the controller's own error", err)
		}
	default:
		t.Error("Refused was not called")
	}
	if s := out.String(); !strings.Contains(s, "yolo") || !strings.Contains(s, "settings are locked") {
		t.Errorf("log = %q, want yolo and the refusal", s)
	}
	if r.m.snapshot().Yolo {
		t.Error("a refused change shows on the icon")
	}
	menu := r.open(t)
	if it, ok := trayItem(menu.items, uint32(tray.ToggleYolo)); !ok || it.Checked {
		t.Errorf("Yolo item = %+v, found %v, want it listed and unchecked", it, ok)
	}

	// The worker outlives a refusal, and the next click asks for the same change again.
	r.ctl.refuse(nil)
	r.m.choose(menu, uint32(tray.ToggleYolo))
	r.close(t)
	if _, updates := r.ctl.log(); len(updates) != 2 || updates[1].Approvals != core.ApproveYolo {
		t.Errorf("writes = %+v, want a second one turning Yolo on", updates)
	}
	if n := len(r.refused); n != 0 {
		t.Errorf("Refused called %d times for a successful save", n)
	}
}

func TestTrayRefusalWhileStoppingIsNotDelivered(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	r.ctl.refuse(errors.New("settings are locked"))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	r.ctl.onUpdate = func() { close(entered); trayBlock(release) }

	r.m.choose(r.open(t), uint32(tray.ToggleYolo))
	trayWait(t, entered, "the save")
	r.m.stop()
	unblock()
	r.close(t)
	if _, updates := r.ctl.log(); len(updates) != 1 {
		t.Errorf("%d saves, want the accepted one", len(updates))
	}
	if n := len(r.refused); n != 0 {
		t.Errorf("Refused called %d times on a stopped tray", n)
	}
}

// A refusal already being delivered when close starts is waited for, never cut loose.
func TestTrayCloseWaitsForRefusedCallback(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	r.ctl.refuse(errors.New("settings are locked"))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	r.m.d.Refused = func(error) { close(entered); trayBlock(release) }

	r.m.choose(r.open(t), uint32(tray.ToggleYolo))
	trayWait(t, entered, "the refusal")
	// The callback runs without the model's lock: the HUD thread can still read and update it.
	trayWait(t, trayGo(func() { r.m.setSnapshot(tray.Snapshot{State: core.StateActing}) }), "a snapshot during Refused")
	closed := trayGo(r.m.close)
	select {
	case <-closed:
		t.Fatal("close returned while Refused ran")
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	trayWait(t, closed, "close")
}

func TestTraySavesAreSerialAndFinishBeforeClose(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	entered, release := make(chan struct{}, 3), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	r.ctl.onUpdate = func() { entered <- struct{}{}; trayBlock(release) }

	// choose returns while the save is stuck: it never runs on the caller's thread.
	for range 3 {
		if !r.m.choose(r.open(t), uint32(tray.ToggleYolo)) {
			t.Fatal("Yolo mode refused")
		}
	}
	trayWait(t, entered, "the first save")
	if !r.m.choose(r.open(t), uint32(tray.Quit)) {
		t.Fatal("Quit refused while a save runs")
	}
	r.m.stop()
	closed := trayGo(r.m.close)
	select {
	case <-closed:
		t.Fatal("close returned with a save in flight")
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	trayWait(t, closed, "close")

	calls, updates := r.ctl.log()
	var modes []core.ApprovalMode
	for _, s := range updates {
		modes = append(modes, s.Approvals)
	}
	if want := []core.ApprovalMode{core.ApproveYolo, core.ApproveConsequential, core.ApproveYolo}; !slices.Equal(modes, want) {
		t.Errorf("saved modes = %v, want %v", modes, want)
	}
	if !slices.Equal(calls, []string{"quit"}) {
		t.Errorf("calls = %v, want quit", calls)
	}
	if r.ctl.overlaps != 0 {
		t.Errorf("%d saves overlapped", r.ctl.overlaps)
	}
	r.close(t)
}

// Run with the race detector: the shell thread, the HUD thread and guards all touch the model.
func TestTrayConcurrentUseStopsAtClose(t *testing.T) {
	r := newTrayRig(t, core.StateIdle, core.ApproveConsequential)
	var accepted int // written by one goroutine, read after it ends
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 200 {
			if menu, ok := r.m.open(); ok && r.m.choose(menu, uint32(tray.ToggleYolo)) {
				accepted++
			}
		}
	})
	wg.Go(func() {
		for i := range 200 {
			r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: i%2 == 0})
			r.m.snapshot()
		}
	})
	wg.Go(func() {
		for i := range 200 {
			r.gate.guard(i%2 == 0)
			r.m.dismiss()
		}
		r.m.close()
	})
	trayWait(t, trayGo(wg.Wait), "the concurrent users")
	_, updates := r.ctl.log()
	if len(updates) != accepted {
		t.Errorf("%d saves for %d accepted toggles", len(updates), accepted)
	}
	if r.ctl.overlaps != 0 {
		t.Errorf("%d saves overlapped", r.ctl.overlaps)
	}
	if _, ok := r.m.open(); ok {
		t.Error("the menu opened after close")
	}
}
