package winhud

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// shellPlat is a tray thread without Windows: one message queue that the thread's loop and an
// open menu's modal loop both read, as a real thread's queue is.
type shellPlat struct {
	shell *trayShell
	msgs  chan func()
	quit  chan struct{}
	done  chan struct{}
	menus chan []tray.Item // each menu shown
	tick  time.Duration    // how often a menu runs work by itself

	mu        sync.Mutex
	clock     uint64
	log       []string
	timers    []time.Duration
	icon      bool
	scan      menuScan // what a look for menu windows finds; zero stands for menuGone
	scans     int
	addErr    error
	modifyErr error
	removeErr error
	trackErr  error
	wakeErr   error
	stuck     bool   // endMenu does not end the menu
	onAdd     func() // runs inside addIcon, unlocked
	onTrack   func() // runs inside trackMenu before its loop, unlocked

	// Tray-thread state.
	inMenu, ended bool
	choice        uint32
}

func (p *shellPlat) note(s string) {
	p.mu.Lock()
	p.log = append(p.log, s)
	p.mu.Unlock()
}

func (p *shellPlat) logged() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log)
}

func (p *shellPlat) set(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn()
}

func (p *shellPlat) wake() error {
	p.mu.Lock()
	err := p.wakeErr
	p.mu.Unlock()
	if err != nil {
		return err
	}
	select {
	case p.msgs <- p.shell.work:
		return nil
	default:
		return errors.New("queue full")
	}
}

func (p *shellPlat) inputClock() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.clock
}

// scanUnknown makes scanMenus report menuUnknown, whose value is the field's zero.
const scanUnknown = menuScan(0xff)

func (p *shellPlat) scanMenus() menuScan {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scans++
	switch p.scan {
	case 0:
		return menuGone
	case scanUnknown:
		return menuUnknown
	}
	return p.scan
}

func (p *shellPlat) addIcon(s tray.Snapshot) error {
	p.mu.Lock()
	hook, err := p.onAdd, p.addErr
	p.log = append(p.log, fmt.Sprintf("add %s %t", s.State, s.Yolo))
	p.icon = err == nil
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	return err
}

func (p *shellPlat) modifyIcon(s tray.Snapshot) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, fmt.Sprintf("modify %s %t", s.State, s.Yolo))
	return p.modifyErr
}

func (p *shellPlat) removeIcon() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log = append(p.log, "remove")
	p.icon = false
	return p.removeErr
}

func (p *shellPlat) trackMenu(items []tray.Item, x, y int) (uint32, error) {
	p.mu.Lock()
	err, hook := p.trackErr, p.onTrack
	p.log = append(p.log, fmt.Sprintf("menu %d,%d", x, y))
	p.mu.Unlock()
	if err != nil {
		return 0, err
	}
	p.inMenu, p.ended, p.choice = true, false, 0
	if hook != nil {
		hook()
	}
	p.menus <- items
	tick := time.NewTicker(p.tick)
	defer tick.Stop()
	for !p.ended {
		select {
		case fn := <-p.msgs:
			fn()
		case <-tick.C:
			p.shell.work()
		case <-p.done:
			p.ended = true
		}
	}
	p.inMenu = false
	return p.choice, nil
}

func (p *shellPlat) endMenu() error {
	p.mu.Lock()
	stuck := p.stuck
	p.log = append(p.log, "end")
	p.mu.Unlock()
	if !stuck {
		p.ended = true
	}
	return nil
}

func (p *shellPlat) setTimer(d time.Duration) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.timers = append(p.timers, d)
	return nil
}

// loop is the tray thread, as uiThread.run drives the shell.
func (p *shellPlat) loop(exited chan<- error) {
	p.shell.settle()
	for {
		select {
		case <-p.quit:
			exited <- p.shell.finish()
			return
		case fn := <-p.msgs:
			fn()
			p.shell.settle()
		}
	}
}

// shellRig is a shell on its fake thread over the real menu model.
type shellRig struct {
	*trayRig
	s      *trayShell
	p      *shellPlat
	exited chan error
	once   sync.Once
	exit   error
}

func newShellRig(t *testing.T, state core.State, prep func(*shellPlat)) *shellRig {
	t.Helper()
	r := &shellRig{trayRig: newTrayRig(t, state, core.ApproveConsequential), exited: make(chan error, 1)}
	r.p = &shellPlat{
		msgs: make(chan func(), 1024), quit: make(chan struct{}), done: make(chan struct{}),
		menus: make(chan []tray.Item, 8), clock: 1000, tick: 5 * time.Millisecond,
	}
	r.s = newTrayShell(r.p, r.m)
	r.p.shell = r.s
	if prep != nil {
		prep(r.p)
	}
	go r.p.loop(r.exited)
	t.Cleanup(func() { _ = r.stop(t) })
	return r
}

// stop ends the thread as the HUD does and returns what finish reported.
func (r *shellRig) stop(t *testing.T) error {
	t.Helper()
	r.once.Do(func() {
		r.s.stop()
		close(r.p.quit)
		select {
		case r.exit = <-r.exited:
		case <-time.After(testWait):
			close(r.p.done) // free a menu the test left stuck
			t.Error("the tray thread did not end")
		}
	})
	return r.exit
}

// do queues fn for the tray thread.
func (r *shellRig) do(t *testing.T, fn func()) {
	t.Helper()
	select {
	case r.p.msgs <- fn:
	case <-time.After(testWait):
		t.Fatal("the tray thread's queue stayed full")
	}
}

// sync waits until the thread handled everything queued so far.
func (r *shellRig) sync(t *testing.T) {
	t.Helper()
	for range 2 { // the second round starts after the first one's settle
		ch := make(chan struct{})
		r.do(t, func() { close(ch) })
		trayWait(t, ch, "the tray thread")
	}
}

// callback sends what the taskbar sends for a click on the icon, stamped now or at a given time.
func (r *shellRig) callback(t *testing.T, at uint32) {
	t.Helper()
	r.do(t, func() { r.s.activated(7, 9, at) })
}

func (r *shellRig) stamp() uint32 {
	r.p.mu.Lock()
	defer r.p.mu.Unlock()
	r.p.clock++
	return uint32(r.p.clock)
}

func (r *shellRig) openMenu(t *testing.T) []tray.Item {
	t.Helper()
	r.sync(t) // the icon is up
	r.callback(t, r.stamp())
	select {
	case items := <-r.p.menus:
		return items
	case <-time.After(testWait):
		t.Fatal("the menu did not open")
		return nil
	}
}

// pick makes id the open menu's own result.
func (r *shellRig) pick(t *testing.T, id tray.Action) {
	t.Helper()
	r.do(t, func() {
		if r.p.inMenu {
			r.p.choice, r.p.ended = uint32(id), true
		}
	})
}

// late runs void inside the open menu, makes id the menu's result right after it and waits
// until the tray thread has dealt with that.
func (r *shellRig) late(t *testing.T, id tray.Action, void func()) {
	t.Helper()
	inMenu := make(chan bool, 1)
	r.do(t, func() {
		inMenu <- r.p.inMenu
		void()
		r.p.choice, r.p.ended = uint32(id), true
	})
	r.sync(t)
	if !<-inMenu {
		t.Fatal("no menu was up to give a result")
	}
}

func (r *shellRig) menuUp() bool {
	r.s.mu.Lock()
	defer r.s.mu.Unlock()
	return r.s.up
}

func (r *shellRig) noMenu(t *testing.T, why string) {
	t.Helper()
	r.sync(t)
	select {
	case <-r.p.menus:
		t.Fatalf("a menu opened %s", why)
	default:
	}
}

func count(log []string, prefix string) int {
	n := 0
	for _, l := range log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

func TestTrayShellShowsUpdatesAndRemovesTheIcon(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.sync(t)
	r.m.setSnapshot(tray.Snapshot{State: core.StateThinking, Yolo: true})
	r.s.refresh()
	r.sync(t)
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if got, want := r.p.logged(), []string{"add idle false", "modify thinking true", "remove"}; !slices.Equal(got, want) {
		t.Fatalf("shell calls %v, want %v", got, want)
	}
	if r.p.icon {
		t.Fatal("the icon outlived the tray")
	}
}

func TestTrayShellOnlyItsOwnResultActs(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.openMenu(t)
	r.wantCalls(t)
	r.pick(t, tray.NewConversation)
	r.sync(t)
	r.wantCalls(t, "new-conversation")

	// No choice, then one callback after another: menus open, nothing acts.
	for range 3 {
		r.openMenu(t)
		r.pick(t, 0)
		r.sync(t)
	}
	r.wantCalls(t, "new-conversation")
}

func TestTrayActivatesOnlyOnMenuEvents(t *testing.T) {
	for ev, want := range map[uint16]bool{
		0x007B: true, 0x0400: true, 0x0401: true,
		0x0200: false, 0x0201: false, 0x0202: false, 0x0204: false, 0x0205: false, 0x0111: false, 0x0405: false, 0: false,
	} {
		if trayActivates(ev) != want {
			t.Errorf("event %#x opens the menu: %t, want %t", ev, !want, want)
		}
	}
}

func TestTrayCallbackAroundAHoldIsDropped(t *testing.T) {
	for k := range guardKinds {
		t.Run(k.String(), func(t *testing.T) {
			r := newShellRig(t, core.StateIdle, nil)
			before := r.stamp()
			r.s.hold(k, true)
			r.callback(t, before)
			r.callback(t, r.stamp())
			r.noMenu(t, "during a hold")
			during := r.stamp()
			r.s.hold(k, false)
			r.callback(t, during)
			r.noMenu(t, "for a click made during the hold")
			r.callback(t, uint32(r.p.inputClock())+50)
			r.noMenu(t, "for a stamp from the future")
			r.openMenu(t) // a fresh click works
			r.pick(t, 0)
		})
	}
}

func TestTrayHoldNeedsEveryGuardReleased(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.s.hold(guardCapture, true)
	r.s.hold(guardPointer, true)
	r.s.hold(guardCapture, false)
	r.callback(t, r.stamp())
	r.noMenu(t, "under the second guard")
	r.s.hold(guardPointer, false)
	r.openMenu(t)
	r.pick(t, 0)
}

func TestTrayHoldClosesTheMenuBeforeAwaitReturns(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.openMenu(t)
	r.s.hold(guardCapture, true)
	if err := r.s.awaitClosed(); err != nil {
		t.Fatal(err)
	}
	up := r.menuUp()
	if up || count(r.p.logged(), "end") == 0 {
		t.Fatalf("menu up %t after the wait, calls %v", up, r.p.logged())
	}
	r.s.hold(guardCapture, false)
	r.sync(t)
	r.wantCalls(t)
}

// A result that arrives after its menu was voided is refused. Talk is the choice because it acts
// before choose returns, so sync sees it if it was let through.
func TestTrayLateResultIsRefused(t *testing.T) {
	for name, void := range map[string]func(*shellRig){
		"hold": func(r *shellRig) { r.s.hold(guardPointer, true) },
		"stop": func(r *shellRig) { r.s.stop() },
		"refresh": func(r *shellRig) {
			r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: true})
			r.s.refresh()
		},
		"taskbar restart": func(r *shellRig) { r.s.taskbarCreated() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newShellRig(t, core.StateIdle, nil)
			r.openMenu(t)
			r.late(t, tray.Talk, func() { void(r) })
			r.wantCalls(t)
		})
	}
	t.Run("control", func(t *testing.T) {
		r := newShellRig(t, core.StateIdle, nil)
		r.openMenu(t)
		r.late(t, tray.Talk, func() {})
		r.wantCalls(t, "listen")
	})
}

func TestTrayAwaitClosedFailsOnAStuckOrLingeringMenu(t *testing.T) {
	r := newShellRig(t, core.StateIdle, func(p *shellPlat) { p.stuck = true })
	r.s.closeWait = 60 * time.Millisecond
	if err := r.s.awaitClosed(); err != nil || r.p.scans != 0 {
		t.Fatalf("before any menu: %v after %d looks for one, want none", err, r.p.scans)
	}
	r.openMenu(t)
	r.s.hold(guardCapture, true)
	if err := r.s.awaitClosed(); !errors.Is(err, errMenuOpen) {
		t.Fatalf("stuck menu: %v", err)
	}
	r.p.set(func() { r.p.stuck, r.p.scan = false, menuShown })
	if err := r.s.awaitClosed(); !errors.Is(err, errMenuOpen) {
		t.Fatalf("a menu still fading out: %v", err)
	}
	r.p.set(func() { r.p.scan = scanUnknown })
	if err := r.s.awaitClosed(); !errors.Is(err, errMenuOpen) {
		t.Fatalf("a look that could not finish: %v", err)
	}
	r.p.set(func() { r.p.scan = menuGone })
	if err := r.s.awaitClosed(); err != nil {
		t.Fatal(err)
	}
	r.p.set(func() { r.p.scan = menuShown }) // no menu since: another look is not needed
	if err := r.s.awaitClosed(); err != nil {
		t.Fatal(err)
	}
}

// A cancel that lands while the menu is being made, with its wake lost, still ends the menu.
func TestTrayCancelWhileTheMenuIsCreated(t *testing.T) {
	for name, cancel := range map[string]func(*shellRig){
		"hold":    func(r *shellRig) { r.s.hold(guardCapture, true) },
		"stop":    func(r *shellRig) { r.s.stop() },
		"refresh": func(r *shellRig) { r.s.refresh() },
		"restart": func(r *shellRig) { r.s.taskbarCreated() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newShellRig(t, core.StateIdle, nil)
			r.p.set(func() {
				r.p.wakeErr = errors.New("queue full")
				r.p.onTrack = func() { cancel(r) }
			})
			r.openMenu(t)
			if err := r.s.awaitClosed(); err != nil {
				t.Fatal(err)
			}
			if count(r.p.logged(), "end") == 0 {
				t.Fatal("nothing ended the menu")
			}
			r.p.set(func() { r.p.wakeErr, r.p.onTrack = nil, nil })
			r.wantCalls(t)
		})
	}
}

func TestTrayRefreshClosesAStaleMenu(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.openMenu(t)
	if !r.m.setSnapshot(tray.Snapshot{State: core.StateIdle, Yolo: true}) {
		t.Fatal("snapshot did not change")
	}
	r.s.refresh()
	r.pick(t, tray.Talk) // too late: the menu is gone
	r.sync(t)
	r.wantCalls(t)
	log := r.p.logged()
	if count(log, "end") != 1 || log[len(log)-1] != "modify idle true" {
		t.Fatalf("shell calls %v, want the menu ended and then the icon redrawn", log)
	}
}

func TestTrayIconFailuresRetryWithBackoffAndLeaveNothing(t *testing.T) {
	down := errors.New("no taskbar")
	r := newShellRig(t, core.StateIdle, func(p *shellPlat) { p.addErr = down })
	r.sync(t)
	for range trayRetries + 3 {
		r.do(t, r.s.retry)
	}
	r.sync(t)
	r.p.mu.Lock()
	timers := slices.Clone(r.p.timers)
	r.p.mu.Unlock()
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(timers, want) {
		t.Fatalf("retries after %v, want %v", timers, want)
	}
	// Explorer comes back.
	r.p.set(func() { r.p.addErr = nil })
	r.do(t, r.s.taskbarCreated)
	r.sync(t)
	r.p.mu.Lock()
	icon := r.p.icon
	r.p.mu.Unlock()
	if !icon {
		t.Fatal("no icon after the taskbar restarted")
	}
}

func TestTrayTaskbarRestartAddsTheIconAgain(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.sync(t)
	for range 3 {
		r.do(t, r.s.taskbarCreated)
		r.sync(t)
	}
	if got, want := r.p.logged(), []string{"add idle false", "add idle false", "add idle false", "add idle false"}; !slices.Equal(got, want) {
		t.Fatalf("shell calls %v, want %v", got, want)
	}
	// A failed update takes the icon away and the retry adds it afresh.
	r.p.set(func() { r.p.modifyErr = errors.New("gone") })
	r.m.setSnapshot(tray.Snapshot{State: core.StateActing})
	r.s.refresh()
	r.sync(t)
	r.do(t, r.s.retry)
	r.sync(t)
	log := r.p.logged()
	if got, want := log[4:], []string{"modify acting false", "remove", "add acting false"}; !slices.Equal(got, want) {
		t.Fatalf("after a failed update: %v, want %v", got, want)
	}
}

// Explorer restarting under an open menu voids it: the choice that follows is refused.
func TestTrayTaskbarRestartVoidsTheMenu(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.openMenu(t)
	r.late(t, tray.Talk, r.s.taskbarCreated)
	r.wantCalls(t)
	want := []string{"add idle false", "menu 7,9", "end", "add idle false"}
	if log := r.p.logged(); !slices.Equal(log, want) {
		t.Fatalf("shell calls %v, want %v", log, want)
	}
	r.openMenu(t)
	r.pick(t, 0)
}

// Without an icon there is nothing to click, so a callback is not the taskbar's.
func TestTrayCallbackNeedsAnIcon(t *testing.T) {
	r := newShellRig(t, core.StateIdle, func(p *shellPlat) { p.addErr = errors.New("no taskbar") })
	r.sync(t)
	r.callback(t, r.stamp())
	r.noMenu(t, "without an icon")
	r.p.set(func() { r.p.addErr = nil })
	r.do(t, r.s.retry)
	r.noMenu(t, "for a callback from before the icon")
	r.openMenu(t)
	r.pick(t, 0)
	r.p.set(func() { r.p.modifyErr = errors.New("gone") })
	r.m.setSnapshot(tray.Snapshot{State: core.StateActing})
	r.s.refresh()
	r.sync(t)
	r.callback(t, r.stamp())
	r.noMenu(t, "after the icon failed")
}

// An icon that could not be taken away is tried again, before the next addition and at the end.
func TestTrayFailedRemovalIsRetriedAndReported(t *testing.T) {
	stays := errors.New("explorer is gone")
	r := newShellRig(t, core.StateIdle, func(p *shellPlat) { p.removeErr = stays })
	r.sync(t)
	if err := r.stop(t); !errors.Is(err, stays) {
		t.Fatalf("finish with an icon up: %v", err)
	}

	r = newShellRig(t, core.StateIdle, func(p *shellPlat) { p.addErr, p.removeErr = stays, stays })
	r.sync(t)
	r.do(t, r.s.retry)
	r.sync(t)
	if err := r.stop(t); !errors.Is(err, stays) {
		t.Fatalf("finish with an icon that may be up: %v", err)
	}
	want := []string{"add idle false", "remove", "remove", "add idle false", "remove", "remove"}
	if got := r.p.logged(); !slices.Equal(got, want) {
		t.Fatalf("shell calls %v, want %v", got, want)
	}

	// One that was taken away after failing leaves nothing to do.
	r = newShellRig(t, core.StateIdle, func(p *shellPlat) { p.addErr = stays })
	r.sync(t)
	if err := r.stop(t); err != nil || count(r.p.logged(), "remove") != 1 {
		t.Fatalf("finish: %v, calls %v", err, r.p.logged())
	}
}

func TestTrayStopClosesTheMenuAndRefusesAnother(t *testing.T) {
	r := newShellRig(t, core.StateIdle, nil)
	r.openMenu(t)
	r.s.stop()
	r.pick(t, tray.Quit)
	r.callback(t, r.stamp())
	r.noMenu(t, "after stop")
	if n := count(r.p.logged(), "end"); n != 1 {
		t.Fatalf("stop ended the menu %d times, want once: %v", n, r.p.logged())
	}
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	r.wantCalls(t)
}

func TestTrayTrackFailureIsNoChoice(t *testing.T) {
	r := newShellRig(t, core.StateIdle, func(p *shellPlat) { p.trackErr = errors.New("no menu") })
	r.callback(t, r.stamp())
	r.sync(t)
	r.wantCalls(t)
	if err := r.s.awaitClosed(); err != nil {
		t.Fatal(err)
	}
	r.p.set(func() { r.p.trackErr = nil })
	r.openMenu(t)
	r.pick(t, 0)
}

// A slow Explorer holds only the tray thread: a guard goes on without waiting for it.
func TestTraySlowTaskbarNeverHoldsAGuard(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	r := newShellRig(t, core.StateIdle, func(p *shellPlat) {
		p.onAdd = sync.OnceFunc(func() { close(entered); trayBlock(release) })
	})
	defer close(release)
	trayWait(t, entered, "the call to Explorer")
	done := trayGo(func() {
		r.s.hold(guardCapture, true)
		r.s.refresh()
		if err := r.s.awaitClosed(); err != nil {
			t.Error(err)
		}
		r.s.hold(guardCapture, false)
	})
	trayWait(t, done, "a guard while Explorer is stuck")
}

// guardedShell is a real overlay guarding a real shell and model over fakes.
func guardedShell(t *testing.T) (*testRig, *shellRig) {
	t.Helper()
	o := newRig(t)
	r := newShellRig(t, core.StateIdle, nil)
	m, err := newTrayModel(trayModelDeps{
		Ctl: r.ctl, Quit: func() {}, Gate: o.o.menuGate, Refused: func(error) {},
		Open: func() {},
	}, core.Status{State: core.StateIdle, Settings: core.DefaultSettings()})
	if err != nil {
		t.Fatal(err)
	}
	r.sync(t)
	r.do(t, func() { r.s.model = m })
	r.sync(t)
	o.o.attachMenu(r.s)
	return o, r
}

func TestGuardsCloseTheMenuBeforeRunning(t *testing.T) {
	for k := range guardKinds {
		t.Run(k.String(), func(t *testing.T) {
			o, r := guardedShell(t)
			r.openMenu(t)
			g := startGuard(o.o, context.Background(), k, nil)
			g.enter(t, o.loop)
			if r.menuUp() {
				t.Error("fn ran with the menu open")
			}
			r.callback(t, r.stamp())
			r.noMenu(t, "inside a guard")
			if err := g.finish(t, o.loop); err != nil {
				t.Fatal(err)
			}
			r.openMenu(t)
			r.pick(t, tray.NewConversation)
			r.sync(t)
			r.wantCalls(t, "new-conversation")
		})
	}
}

func TestGuardFailsWhenTheMenuStays(t *testing.T) {
	for k := range guardKinds {
		t.Run(k.String(), func(t *testing.T) {
			o, r := guardedShell(t)
			r.s.closeWait = 40 * time.Millisecond
			r.openMenu(t)
			r.pick(t, 0)
			r.sync(t)
			r.p.set(func() { r.p.scan = menuShown }) // its window stays
			_, before := o.plat.counts()
			g := startGuard(o.o, context.Background(), k, nil)
			if err := g.wait(t, o.loop); !errors.Is(err, errMenuOpen) {
				t.Fatalf("guard: %v", err)
			}
			if g.ran.Load() {
				t.Fatal("fn ran with a menu on screen")
			}
			if _, after := o.plat.counts(); after != before {
				t.Fatal("the compositor was flushed before the menu closed")
			}
			// The hold ends with the failed guard.
			r.p.set(func() { r.p.scan = menuGone })
			r.openMenu(t)
			r.pick(t, 0)
		})
	}
}

func TestMixedGuardsKeepTheMenuAwayUntilTheLast(t *testing.T) {
	o, r := guardedShell(t)
	a := startGuard(o.o, context.Background(), guardCapture, nil)
	a.enter(t, o.loop)
	b := startGuard(o.o, context.Background(), guardPointer, nil)
	b.enter(t, o.loop)
	if err := a.finish(t, o.loop); err != nil {
		t.Fatal(err)
	}
	r.do(t, r.s.taskbarCreated) // Explorer restarts meanwhile
	r.callback(t, r.stamp())
	r.noMenu(t, "under the pointer guard")
	if err := b.finish(t, o.loop); err != nil {
		t.Fatal(err)
	}
	r.openMenu(t)
	r.pick(t, 0)
}

func TestMenuGateFollowsGuardsAndLateRestores(t *testing.T) {
	o := newRig(t)
	gen, open := o.o.menuGate()
	if !open {
		t.Fatal("closed with no guard")
	}
	g := startGuard(o.o, context.Background(), guardPointer, nil)
	g.enter(t, o.loop)
	if g2, open := o.o.menuGate(); open || g2 == gen {
		t.Fatalf("under a guard: open %t, generation %d then %d", open, gen, g2)
	}
	o.loop.failPosts(errors.New("queue full"))
	if err := g.finish(t, o.loop); err == nil {
		t.Fatal("a restoration that could not be queued went unreported")
	}
	if _, open := o.o.menuGate(); open {
		t.Fatal("open while the restoration is owed")
	}
	o.loop.failPosts(nil)
	if _, err := o.o.tick(o.clock.now()); err != nil {
		t.Fatal(err)
	}
	if _, open := o.o.menuGate(); !open {
		t.Fatal("closed after the late restoration")
	}
	if err := o.o.close(); err != nil {
		t.Fatal(err)
	}
	if _, open := o.o.menuGate(); open {
		t.Fatal("open after the overlay closed")
	}
}

// A menu attached while a guard holds starts held.
func TestAttachMenuUnderAGuard(t *testing.T) {
	o := newRig(t)
	g := startGuard(o.o, context.Background(), guardCapture, nil)
	g.enter(t, o.loop)
	r := newShellRig(t, core.StateIdle, nil)
	o.o.attachMenu(r.s)
	r.callback(t, r.stamp())
	r.noMenu(t, "under a guard older than the tray")
	if err := g.finish(t, o.loop); err != nil {
		t.Fatal(err)
	}
	r.openMenu(t)
	r.pick(t, 0)
}

func TestLoopTellsTheTrayWhatChanged(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateIdle})
	var seen []tray.Snapshot
	r.l.trayChanged = func(s tray.Snapshot) { seen = append(seen, s) }
	r.event(core.Event{Kind: core.EvState, State: core.StateThinking, Turn: 1})
	r.event(core.Event{Kind: core.EvLevel, Level: 0.5, Turn: 1})
	r.ctl.settings.Approvals = core.ApproveYolo
	r.event(core.Event{Kind: core.EvSettings})
	want := []tray.Snapshot{{State: core.StateThinking}, {State: core.StateThinking, Yolo: true}}
	if !slices.Equal(seen, want) {
		t.Fatalf("tray heard %v, want %v", seen, want)
	}
	r.noFailures(t)
}

// requiresIdle is the backend's Yolo refusal as the copybook recognizes it.
type requiresIdle struct{}

func (requiresIdle) Error() string          { return "a turn is running" }
func (requiresIdle) YoloRequiresIdle() bool { return true }

func frameShows(f *Frame, s string) bool {
	return f != nil && slices.ContainsFunc(f.Texts, func(x Text) bool { return x.S == s })
}

func TestRefusalNoticeShowsInTheHUD(t *testing.T) {
	want := copybook.Text(copybook.YoloRequiresIdle)
	for name, refused := range map[string]error{
		"bare":    requiresIdle{},
		"wrapped": fmt.Errorf("save settings: %w", requiresIdle{}),
	} {
		t.Run(name, func(t *testing.T) {
			r := newLoopRig(t, core.Status{State: core.StateIdle})
			r.event(core.Event{Kind: core.EvState, State: core.StateThinking, Conversation: "c1", Turn: 2})
			q := newUIQueue()
			notify := refusalNotice(q.post, r.l.apply)

			notify(errors.New("disk full"))
			notify(nil)
			q.drain()
			r.l.settle()
			if v := r.l.model.View(); v.Notice != "" {
				t.Fatalf("notice %q for an error that is no refusal", v.Notice)
			}
			notify(refused)
			if v := r.l.model.View(); v.Notice != "" {
				t.Fatal("the notice was applied off the UI thread")
			}
			q.drain()
			r.l.settle()
			if v := r.l.model.View(); v.Yolo || v.State != core.StateThinking || v.Conversation != "c1" || v.Turn != 2 {
				t.Fatalf("a refusal changed more than the notice: %+v", v)
			}
			if !frameShows(r.l.frame, want) || !r.passive().visible {
				t.Fatalf("the capsule (visible %t) does not show %q in full: %+v", r.passive().visible, want, r.l.frame)
			}
			r.noFailures(t)

			// Once the HUD stops nothing is applied, and the save worker is not held up.
			q.stop()
			trayWait(t, trayGo(func() {
				refusalNotice(q.post, func(core.Event) { t.Error("applied after the HUD stopped") })(refused)
			}), "a refusal after the HUD stopped")
			q.drain()
		})
	}
}
