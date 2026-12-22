//go:build windows

package winhud

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/settings"
)

// The settings window lives on a thread of its own, as the tray does: moving, resizing and
// scrolling run modal loops, which would stall the HUD thread and every guard waiting on it.
//
// Neither thread ever waits on the other except in one direction: the HUD thread sends the
// window its guard changes, bounded by guardSendWait. The settings thread only posts.

var (
	procSendMessageTimeoutW = user32.NewProc("SendMessageTimeoutW")
	procIsDialogMessageW    = user32.NewProc("IsDialogMessageW")
)

const (
	// wmSettingsGuard shows (wParam 1) or hides (0) the window and answers 1 once confirmed.
	wmSettingsGuard = wmApp + 20
	guardSendWait   = time.Second
	smtoAbortIfHung = 0x0002

	settingsExitWait = 3 * time.Second
)

// settingsHost is what the settings thread asks of the HUD. Every func returns at once.
type settingsHost struct {
	// present shows the window through the overlay; dismiss hides it the same way.
	present func(hwnd uintptr)
	dismiss func()
	// guarded reports that fazai may be injecting input.
	guarded func() bool
	// applied runs once per successful save.
	applied func(core.Settings)
}

// settingsWindow is the settings thread, its window and the model behind it.
type settingsWindow struct {
	q    *uiQueue
	host settingsHost
	ctl  core.Controller
	done chan struct{}

	started atomic.Bool
	mu      sync.Mutex
	t       *uiThread // nil unless the loop may run, so stop never signals a closed event
	halt    bool

	since atomic.Uint64 // input stamped at or before this predates the last guard change

	// Settings-thread state.
	model *settings.Model
	view  settingsView
}

func newSettingsWindow(host settingsHost) *settingsWindow {
	return &settingsWindow{q: newUIQueue(), host: host, done: make(chan struct{})}
}

// start runs the thread; the window itself is made at the first open. Work posted before
// waits for it. Call it once.
func (w *settingsWindow) start(ctl core.Controller) {
	if !w.started.CompareAndSwap(false, true) {
		return
	}
	w.ctl = ctl
	go w.run()
}

// post queues fn for the settings thread.
func (w *settingsWindow) post(what string, fn func()) {
	if err := w.q.post(fn); err != nil {
		slog.Warn("winhud: settings window", "change", what, "err", err)
	}
}

// open asks for the window: made and shown the first time, brought forward after.
func (w *settingsWindow) open() { w.post("open", w.present) }

// event hands the model the events the page shows; the rest never wake the thread.
func (w *settingsWindow) event(ev core.Event) {
	switch ev.Kind {
	case core.EvNotice, core.EvHealth, core.EvModels, core.EvSettings:
		w.post(string(ev.Kind), func() {
			if w.model.Apply(ev) {
				w.refresh()
			}
		})
	}
}

func (w *settingsWindow) run() {
	// The thread is never unlocked, so a window that outlives cleanup goes with it.
	runtime.LockOSThread()
	defer close(w.done)
	defer w.q.stop()
	if err := w.loop(); err != nil {
		slog.Warn("winhud: settings window stopped", "err", err)
	}
}

func (w *settingsWindow) loop() (err error) {
	t, err := newUIThread()
	if err != nil {
		return err
	}
	release, terr := themedControls()
	if terr != nil {
		slog.Debug("winhud: settings window uses classic controls", "err", terr)
		release = func() {}
	}
	defer func() {
		w.mu.Lock()
		w.t = nil
		w.mu.Unlock()
		err = errors.Join(err, w.destroy())
		release()
		err = errors.Join(err, t.close())
	}()
	w.model = settings.NewModel(w.ctl, w.host.applied)
	t.filter = w.filter
	w.mu.Lock()
	w.t = t
	halt := w.halt
	w.mu.Unlock()
	if halt {
		return nil
	}
	if err := w.q.attach(t.signalWake); err != nil {
		return err
	}
	return t.run(w.q.drain, func() {}, func() {})
}

// stop ends the thread without waiting.
func (w *settingsWindow) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.halt = true
	if w.t != nil {
		if err := w.t.signalQuit(); err != nil {
			slog.Debug("winhud: stop the settings window", "err", err)
		}
	}
}

// join waits for a stopped thread, off the HUD thread, for a bounded time: a modal move or
// size loop ends only with the user.
func (w *settingsWindow) join() {
	if !w.started.Load() {
		w.q.stop()
		return
	}
	timer := time.NewTimer(settingsExitWait)
	defer timer.Stop()
	select {
	case <-w.done:
	case <-timer.C:
		slog.Warn("winhud: the settings window did not close in time")
	}
}

// settingsSurface is the window as the overlay drives it, from the HUD thread.
type settingsSurface struct{ hwnd uintptr }

var _ surfaceOps = settingsSurface{}

func (s settingsSurface) handle() uintptr { return s.hwnd }

// setVisible has the window's own thread do it and confirm it, since only that thread can
// give up the keyboard focus. No answer in time is a failure, so the guard fails closed.
func (s settingsSurface) setVisible(on bool) error {
	if !windows.IsWindow(windows.HWND(s.hwnd)) {
		if on {
			return errors.New("winhud: the settings window is destroyed")
		}
		return nil
	}
	var want, got uintptr
	if on {
		want = 1
	}
	// ABI: SendMessageTimeoutW(HWND, UINT, WPARAM, LPARAM, UINT flags, UINT ms, DWORD_PTR*
	// result) returns 0 on failure or timeout; got is Go memory kept alive for the call.
	r, lastErr := call(procSendMessageTimeoutW, s.hwnd, wmSettingsGuard, want, 0, smtoAbortIfHung,
		uintptr(guardSendWait/time.Millisecond), uintptr(unsafe.Pointer(&got)))
	runtime.KeepAlive(&got)
	if r == 0 {
		return failed("reach the settings window", lastErr)
	}
	if got != 1 || windows.IsWindowVisible(windows.HWND(s.hwnd)) != on {
		return fmt.Errorf("winhud: settings window visibility or focus did not change to %t", on)
	}
	return nil
}

func (s settingsSurface) setPassThrough(on bool) error {
	if on {
		return errWindowTakesInput
	}
	return nil
}

func (s settingsSurface) present(*canvas, int, int) error {
	return errors.New("winhud: the settings window draws itself")
}

// destroy does nothing: the settings thread owns the window.
func (s settingsSurface) destroy() error { return nil }
