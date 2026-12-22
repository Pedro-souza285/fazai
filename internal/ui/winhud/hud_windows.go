//go:build windows

package winhud

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/ui/tray"
)

// HUD is fazai's face on Windows: the capsule on its own locked OS thread, with the overlay
// that guards captures and pointer input, and the settings window. The Windows HUD has no text
// entry, main window or history; those stay with `fazai ctl` and the tray.
//
// From PR #3 (4e23de0): the native layered-window HUD and its message loop, rebuilt on the
// phase 2 model, overlay guards and controller contracts.
type HUD struct {
	q     *uiQueue
	ov    *overlay
	ovErr error
	ran   atomic.Bool

	// UI-thread state; a sandbox test reads it through q.post.
	plat *winPlatform
	loop *hudLoop

	notif *winTray // nil without a tray; Run reads it once the UI thread ended

	prefs *settingsWindow
	// prefsRef is the settings window's place among the guarded surfaces. UI-thread state.
	prefsRef  *surfaceRef
	prefsHWND uintptr
}

// New makes the HUD. It touches no window: the overlay exists at once, so the core can hold
// it before Run, and anything it posts waits for the UI thread.
func New() *HUD {
	h := &HUD{q: newUIQueue()}
	h.prefs = newSettingsWindow(h.settingsHost())
	h.ov, h.ovErr = newOverlay(overlayDeps{
		Post:       h.q.post,
		Done:       h.q.done(),
		NewPassive: h.newPassive,
		Platform:   win32OverlayPlatform{},
		NewText:    newText,
		Now:        time.Now,
	})
	if h.ovErr != nil {
		h.ov = nil
		h.q.stop()
	}
	return h
}

// Overlay is the HUD's overlay. When it could not be made, every guard fails and never runs
// its function, so nothing is captured or clicked with the HUD unprotected; Run reports why.
func (h *HUD) Overlay() core.Overlay {
	if h.ovErr != nil {
		return unavailableOverlay{err: h.ovErr}
	}
	return h.ov
}

// Show opens the settings window for "window" (and "settings"), from any goroutine. There is
// no text entry on Windows, so "hud" shows nothing.
func (h *HUD) Show(what string) {
	switch what {
	case "window", "settings":
		h.prefs.open()
	default:
		slog.Debug("winhud: nothing to show on Windows", "what", what)
	}
}

// Run shows the HUD until ctx ends or it fails. It runs the UI on a new goroutine locked to
// its OS thread for good: if a window outlives cleanup, the thread's exit takes it along.
func (h *HUD) Run(ctx context.Context, ctl core.Controller) error {
	if !h.ran.CompareAndSwap(false, true) {
		return errors.New("winhud: the HUD already ran")
	}
	if h.ovErr != nil {
		return fmt.Errorf("winhud: start the overlay: %w", h.ovErr)
	}
	if ctl == nil {
		h.shutdownEarly()
		return errors.New("winhud: no controller")
	}
	if ctx.Err() != nil {
		h.shutdownEarly()
		return nil
	}
	errc := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		errc <- h.run(ctx, ctl)
	}()
	err := <-errc
	if h.notif != nil {
		h.notif.join()
	}
	h.prefs.join()
	return err
}

// shutdownEarly releases overlay waiters when the UI thread never starts: the queue's done
// wakes them, and nothing posted ever runs. The overlay has no windows yet.
func (h *HUD) shutdownEarly() {
	h.q.stop()
	h.prefs.q.stop()
}

// run is the UI thread. The process is already per-monitor DPI aware (the daemon prepares the
// platform before New; native tests do it themselves). Cleanup order matters: the context
// watcher and the pump have returned before anything closes, the loop's windows go before the
// overlay closes (failing its waiters), the queue stops (waking the rest through done) before
// the events close, once nothing can signal them.
func (h *HUD) run(ctx context.Context, ctl core.Controller) (err error) {
	t, err := newUIThread()
	if err != nil {
		// This goroutine is the UI thread, so the overlay may close here.
		err = errors.Join(err, h.ov.close())
		h.shutdownEarly()
		return err
	}
	var (
		mu      sync.Mutex
		failure []error
	)
	record := func(e error) {
		mu.Lock()
		failure = append(failure, e)
		mu.Unlock()
	}
	fail := func(e error) {
		record(e)
		if qerr := t.signalQuit(); qerr != nil {
			record(qerr)
		}
	}
	plat := &winPlatform{t: t}
	l := newHUDLoop(plat, overlayLink{h.ov}, ctl, time.Now, fail)
	plat.changed = l.displaysChanged
	h.plat, h.loop = plat, l

	var (
		unsub   func()
		stopAll = make(chan struct{})
		helpers sync.WaitGroup
	)
	defer func() {
		if h.notif != nil {
			h.notif.stop() // Run joins it, off this thread
		}
		h.releaseSettings() // out of the guards before its window goes
		h.prefs.stop()      // Run joins it, off this thread
		close(stopAll)
		if unsub != nil {
			unsub()
		}
		helpers.Wait()
		errs := []error{err, l.close(), h.ov.close()}
		h.q.stop()
		errs = append(errs, t.close())
		mu.Lock()
		errs = append(errs, failure...)
		mu.Unlock()
		err = errors.Join(errs...)
	}()

	// The context watcher is joined before the events close, so a quit signal never reaches a
	// closed (or reused) handle.
	helpers.Add(1)
	go func() {
		defer helpers.Done()
		select {
		case <-ctx.Done():
			if qerr := t.signalQuit(); qerr != nil {
				record(qerr)
			}
		case <-stopAll:
		}
	}()
	if err := h.q.attach(t.signalWake); err != nil {
		return err
	}
	// Subscribe before reading Status so no event falls between the seed and the stream.
	ch, stop := ctl.Subscribe()
	unsub = stop
	st := ctl.Status()
	if err := l.start(st); err != nil {
		return err
	}
	h.notif = h.startTray(ctl, st, func() {
		if qerr := t.signalQuit(); qerr != nil {
			record(qerr)
		}
	})
	h.prefs.start(ctl)
	apply := func(ev core.Event) {
		l.apply(ev)
		h.prefs.event(ev)
	}
	pump := &eventPump{post: h.q.post, apply: apply, fail: fail, ended: func() {
		// A stream that closes as the daemon shuts down is expected; otherwise the HUD would
		// sit on stale state, so it stops.
		if ctx.Err() == nil {
			fail(errStreamEnded)
		}
	}}
	helpers.Add(1)
	go func() {
		defer helpers.Done()
		pump.run(ch, stopAll)
	}()
	return t.run(h.q.drain, l.settle, l.timer)
}

// startTray puts fazai in the notification area, on the UI thread. The HUD works the same
// without it, so a failure is only logged. quit runs on the UI thread.
func (h *HUD) startTray(ctl core.Controller, st core.Status, quit func()) *winTray {
	m, err := newTrayModel(trayModelDeps{
		Ctl: ctl,
		Quit: func() {
			if err := h.q.post(quit); err != nil {
				slog.Debug("winhud: quit from the tray", "err", err)
			}
		},
		Gate: h.ov.menuGate,
		Refused: refusalNotice(h.q.post, func(ev core.Event) {
			h.loop.apply(ev)
			h.prefs.event(ev)
		}),
		Open: func() { h.Show("window") },
	}, st)
	if err != nil {
		slog.Warn("winhud: tray unavailable", "err", err)
		return nil
	}
	w := newWinTray(m)
	h.ov.attachMenu(w.shell)
	h.loop.trayChanged = func(s tray.Snapshot) {
		if m.setSnapshot(s) {
			w.shell.refresh()
		}
	}
	go w.run()
	return w
}

// newPassive makes a passive window for the overlay, on the UI thread.
func (h *HUD) newPassive() (surfaceOps, error) {
	if h.plat == nil {
		return nil, errors.New("winhud: the HUD thread is not running")
	}
	return h.plat.newSurface(rolePassive, nil)
}

// overlayLink adapts the overlay's registration to the loop's view of it.
type overlayLink struct{ *overlay }

func (o overlayLink) register(role surfaceRole, ops surfaceOps) (intent, error) {
	ref, err := o.overlay.register(role, ops)
	if err != nil {
		return nil, err
	}
	return ref, nil
}

// winPlatform is the loop's OS: monitors from the desktop backend, HUD windows, GDI text and
// the thread timer.
type winPlatform struct {
	t       *uiThread
	changed func()
}

func (p *winPlatform) screens() ([]screen, error) {
	outs, err := (&win32.Screen{}).Outputs(context.Background())
	if err != nil {
		return nil, err
	}
	ss := make([]screen, 0, len(outs))
	for _, o := range outs {
		dev, err := devRect(o.Logical)
		if err != nil {
			return nil, err
		}
		m, err := monitorNear(dev)
		if err != nil {
			return nil, err
		}
		ss = append(ss, screen{d: display{Out: o, Dev: dev, Sc: m.sc}, work: m.work})
	}
	return ss, nil
}

func (p *winPlatform) newSurface(role surfaceRole, in pointerSink) (surfaceOps, error) {
	w, err := newHUDWindow(role, in, p.changed)
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (p *winPlatform) newText(sc scale) (textRaster, func() error, error) { return newText(sc) }

func (p *winPlatform) setTimer(d time.Duration) error { return p.t.setTimer(d) }

func (p *winPlatform) stopTimer() error { return p.t.stopTimer() }

func (p *winPlatform) inputClock() uint64 { return p.t.inputClock() }

// newText makes GDI fonts for a DPI with the function that frees them.
func newText(sc scale) (textRaster, func() error, error) {
	t, err := newGDIText(sc)
	if err != nil {
		return nil, nil, err
	}
	return t, t.close, nil
}
