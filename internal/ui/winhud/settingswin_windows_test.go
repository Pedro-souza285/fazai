//go:build windows

package winhud

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
)

// The settings window's native tests keep it hidden throughout: nothing here shows it, takes
// the foreground or sends real input. Messages are posted or sent to the test's own window.

type prefsRig struct {
	w         *settingsWindow
	ctl       *fake.Controller
	guarded   atomic.Bool
	asked     chan struct{} // one per input message the filter judged
	presented chan uintptr
	dismissed chan struct{}
	applied   chan core.Settings
}

func newPrefsRig(t *testing.T) *prefsRig {
	t.Helper()
	r := &prefsRig{ctl: fake.New(), asked: make(chan struct{}, 64), presented: make(chan uintptr, 8),
		dismissed: make(chan struct{}, 8), applied: make(chan core.Settings, 8)}
	r.w = newSettingsWindow(settingsHost{
		present: func(h uintptr) { r.presented <- h },
		dismiss: func() { r.dismissed <- struct{}{} },
		guarded: func() bool {
			select {
			case r.asked <- struct{}{}:
			default:
			}
			return r.guarded.Load()
		},
		applied: func(s core.Settings) { r.applied <- s },
	})
	events, unsubscribe := r.ctl.Subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ev := range events {
			r.w.event(ev)
		}
	}()
	r.w.start(r.ctl)
	t.Cleanup(func() {
		unsubscribe()
		r.w.stop()
		r.w.join()
	})
	r.w.open()
	prefsReceive(t, r.presented, "the window to be made")
	return r
}

func prefsReceive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(testWait):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// on runs fn on the settings thread and waits for it.
func (r *prefsRig) on(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	if err := r.w.q.post(func() { defer close(done); fn() }); err != nil {
		t.Fatal(err)
	}
	prefsReceive(t, done, "the settings thread")
}

// eventually polls ok on the settings thread.
func (r *prefsRig) eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(testWait)
	for {
		var met bool
		r.on(t, func() { met = ok() })
		if met {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (r *prefsRig) ctlHandle(t *testing.T, id ctlID) (h uintptr) {
	t.Helper()
	r.on(t, func() { h = r.w.view.ctls[id] })
	return h
}

// press is BM_CLICK's effect without needing an active window.
func (r *prefsRig) press(t *testing.T, id ctlID) {
	t.Helper()
	r.on(t, func() {
		c := r.w.view.ctls[id]
		switch r.w.view.kinds[id] {
		case kindRadio:
			for _, g := range choiceGroups() {
				if i := int(id - g.first); i >= 0 && i < len(g.options) {
					for j := range g.options {
						sendMsg(r.w.view.ctls[g.first+ctlID(j)], bmSetCheck, 0, 0)
					}
					sendMsg(c, bmSetCheck, 1, 0)
				}
			}
		}
		sendMsg(r.w.view.body, wmCommand, uintptr(id), c)
	})
}

func (r *prefsRig) typeInto(t *testing.T, id ctlID, s string) {
	t.Helper()
	// Setting an edit's text raises EN_CHANGE just as typing does.
	r.on(t, func() { setText(r.w.view.ctls[id], s) })
}

func shown(h uintptr) bool { return styleOf(h)&wsVisible != 0 }

func TestSettingsWindowIsBuiltHiddenWithStandardControls(t *testing.T) {
	r := newPrefsRig(t)
	r.on(t, func() {
		v := &r.w.view
		if windows.IsWindowVisible(windows.HWND(v.hwnd)) {
			t.Error("the window showed itself; only the overlay may")
		}
		class := make([]uint16, 64)
		n, err := windows.GetClassName(windows.HWND(v.hwnd), &class[0], int32(len(class)))
		if err != nil || windows.UTF16ToString(class[:n]) != win32.SettingsWindowClass {
			t.Errorf("class %q, %v", windows.UTF16ToString(class[:n]), err)
		}
		if got := windowTextOf(v.hwnd); got != "fazai settings" {
			t.Errorf("title %q", got)
		}
		for _, s := range settingsControls() {
			c := v.ctls[s.id]
			if !windows.IsWindow(windows.HWND(c)) {
				t.Errorf("control %d is missing", s.id)
			}
			if s.text != "" && windowTextOf(c) != s.text {
				t.Errorf("control %d reads %q, want %q", s.id, windowTextOf(c), s.text)
			}
		}
		// Tab visits one choice per group, in reading order.
		var order []ctlID
		first, _ := call(procGetNextDlgTabItem, v.hwnd, 0, 0)
		for c := first; c != 0; {
			order = append(order, v.ids[c])
			c, _ = call(procGetNextDlgTabItem, v.hwnd, c, 0)
			if c == first || len(order) > 40 {
				break
			}
		}
		want := []ctlID{ctlAgent0, ctlSearch, ctlModels, ctlEffort0, ctlApprove0, ctlTakeover, ctlLanguage, ctlFollowUp, ctlOverlay, ctlEdge0}
		if !slices.Equal(order, want) {
			t.Errorf("tab order %v, want %v", order, want)
		}
	})
}

func TestSettingsWindowSavesAndShowsRefusals(t *testing.T) {
	r := newPrefsRig(t)
	save := r.ctlHandle(t, ctlSave)
	if usable(save) {
		t.Fatal("Save enabled on a clean page")
	}
	r.press(t, ctlApprove3)
	r.press(t, ctlEdge1)
	r.typeInto(t, ctlLanguage, "pt-BR")
	r.on(t, func() {
		if !shown(r.w.view.ctls[ctlYoloWarning]) || !usable(save) {
			t.Error("a Yolo draft shows no warning or offers no save")
		}
	})
	r.press(t, ctlSave)
	got := prefsReceive(t, r.applied, "the save")
	if got.Approvals != core.ApproveYolo || got.HUDEdge != "bottom" || got.Language != "pt-BR" || r.ctl.Settings() != got {
		t.Fatalf("saved %+v", got)
	}
	r.on(t, func() {
		if !shown(r.w.view.ctls[ctlApplied]) || usable(save) {
			t.Error("no Applied after a save")
		}
	})

	r.typeInto(t, ctlFollowUp, "soon")
	r.press(t, ctlSave)
	r.on(t, func() {
		failure := r.w.view.ctls[ctlFailure]
		if !shown(failure) || !strings.Contains(windowTextOf(failure), "duration") {
			t.Errorf("failure line %q", windowTextOf(failure))
		}
		if windowTextOf(r.w.view.ctls[ctlFollowUp]) != "soon" {
			t.Error("the refused draft was lost")
		}
	})
	r.press(t, ctlDiscard)
	r.on(t, func() {
		if shown(r.w.view.ctls[ctlFailure]) || windowTextOf(r.w.view.ctls[ctlFollowUp]) != "3m0s" {
			t.Error("Discard left the failure or the draft")
		}
	})
}

func TestSettingsWindowFollowsModelsAndExternalChanges(t *testing.T) {
	r := newPrefsRig(t)
	list := r.ctlHandle(t, ctlModels)
	const lbGetCount = 0x018B
	r.eventually(t, "the model list", func() bool { return sendMsg(list, lbGetCount, 0, 0) == 4 })
	r.on(t, func() {
		sendMsg(list, lbSetCurSel, 2, 0)
		sendMsg(r.w.view.body, wmCommand, uintptr(ctlModels)|lbnSelChange<<16, list)
		if got := r.w.model.View().Form.Model; got != "sonnet" {
			t.Errorf("draft model %q", got)
		}
	})
	next := r.ctl.Settings()
	next.ShowOverlay = false
	if err := r.ctl.UpdateSettings(next); err != nil {
		t.Fatal(err)
	}
	overlayBox := r.ctlHandle(t, ctlOverlay)
	r.eventually(t, "the external change", func() bool { return sendMsg(overlayBox, bmGetCheck, 0, 0) == 0 })
}

// Posted keys stand for fazai's injected ones: under a pointer guard they do nothing.
func TestSettingsWindowRefusesInputUnderAGuard(t *testing.T) {
	r := newPrefsRig(t)
	r.typeInto(t, ctlLanguage, "pt-BR")
	field := r.ctlHandle(t, ctlLanguage)
	enter := func() {
		t.Helper()
		for len(r.asked) > 0 {
			<-r.asked
		}
		if ok, lastErr := call(procPostMessageW, field, wmKeyDown, vkReturn, 0); ok == 0 {
			t.Fatal(lastErr)
		}
		prefsReceive(t, r.asked, "the key to be judged")
	}
	r.guarded.Store(true)
	enter()
	r.on(t, func() {
		if !r.w.model.View().Dirty {
			t.Error("Enter saved under a guard")
		}
	})
	r.guarded.Store(false)
	enter()
	if got := prefsReceive(t, r.applied, "Enter to save"); got.Language != "pt-BR" {
		t.Fatalf("saved %+v", got)
	}
}

func TestSettingsWindowEscAndCloseDismissWithoutDestroying(t *testing.T) {
	r := newPrefsRig(t)
	hwnd := uintptr(0)
	r.on(t, func() { hwnd = r.w.view.hwnd })
	search := r.ctlHandle(t, ctlSearch)
	if ok, lastErr := call(procPostMessageW, search, wmKeyDown, vkEscape, 0); ok == 0 {
		t.Fatal(lastErr)
	}
	prefsReceive(t, r.dismissed, "Esc")
	sendMsg(hwnd, wmClose, 0, 0)
	prefsReceive(t, r.dismissed, "close")
	if !windows.IsWindow(windows.HWND(hwnd)) {
		t.Fatal("closing destroyed the window and its drafts")
	}
	// A second open reuses it.
	r.w.open()
	if again := prefsReceive(t, r.presented, "a second open"); again != hwnd {
		t.Fatalf("a second open made another window")
	}
	r.w.stop()
	r.w.join()
	if windows.IsWindow(windows.HWND(hwnd)) {
		t.Fatal("stopping left the window")
	}
	if err := (settingsSurface{hwnd}).setVisible(false); err != nil {
		t.Fatalf("a destroyed window is hidden: %v", err)
	}
	if (settingsSurface{hwnd}).setVisible(true) == nil {
		t.Fatal("showed a destroyed window")
	}
}

// The guard's hide is confirmed by the window's own thread, and fails closed without an answer.
func TestSettingsSurfaceHideIsConfirmed(t *testing.T) {
	r := newPrefsRig(t)
	var hwnd uintptr
	r.on(t, func() { hwnd = r.w.view.hwnd })
	s := settingsSurface{hwnd}
	if err := s.setVisible(false); err != nil {
		t.Fatal(err)
	}
	if err := (win32OverlayPlatform{}).exclude(hwnd); err != nil {
		t.Fatalf("exclude from capture: %v", err)
	}
	if s.setPassThrough(true) == nil {
		t.Fatal("the window claimed to let input through")
	}
	release := make(chan struct{})
	if err := r.w.q.post(func() { <-release }); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	err := s.setVisible(false)
	close(release)
	if err == nil {
		t.Fatal("a stuck window reported itself hidden")
	}
}

func TestSettingsWindowScalesAndScrolls(t *testing.T) {
	r := newPrefsRig(t)
	r.on(t, func() {
		v := &r.w.view
		before := v.line
		to := rect{0, 0, 700, 420}
		dpi := uintptr(v.sc.dpi * 2)
		sendMsg(v.hwnd, wmDPIChanged, dpi|dpi<<16, uintptr(unsafe.Pointer(&to)))
		if v.line <= before {
			t.Errorf("line height %d did not grow from %d", v.line, before)
		}
		if v.layout.content <= v.viewH {
			t.Fatalf("content %d fits a %d view: nothing to scroll", v.layout.content, v.viewH)
		}
		w := r.w
		w.scrollBody(1 << 20)
		if v.scroll != v.layout.content-v.viewH {
			t.Errorf("scrolled to %d", v.scroll)
		}
		w.scrollBody(0)
		w.wheel(-120)
		if v.scroll == 0 {
			t.Error("the wheel did not scroll")
		}
	})
}

func TestSettingsWindowIsNotAWindowTheAgentCanUse(t *testing.T) {
	r := newPrefsRig(t)
	var hwnd uintptr
	r.on(t, func() { hwnd = r.w.view.hwnd })
	ws := win32.NewWindows(nil)
	list, err := ws.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range list {
		if h, err := win32.Handle(w.ID); err == nil && h == hwnd {
			t.Fatal("the settings window is listed")
		}
	}
}

// Show reaches a window registered with the HUD's real overlay. A pointer guard is held
// throughout, so it never appears. The test goroutine plays the HUD thread.
func TestShowRegistersTheSettingsWindowUnderTheGuards(t *testing.T) {
	h := New()
	if h.ovErr != nil {
		t.Fatal(h.ovErr)
	}
	if err := h.q.attach(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		h.releaseSettings()
		h.prefs.stop()
		h.prefs.join()
		h.q.stop()
	})
	drainUntil := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(testWait)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			h.q.drain()
			time.Sleep(time.Millisecond)
		}
	}

	entered, release := make(chan struct{}), make(chan struct{})
	guarded := make(chan error, 1)
	go func() {
		guarded <- h.ov.PassThrough(context.Background(), func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	isClosed := func(ch <-chan struct{}) func() bool {
		return func() bool {
			select {
			case <-ch:
				return true
			default:
				return false
			}
		}
	}
	drainUntil("the guard", isClosed(entered))

	h.Show("hud")
	h.Show("settings")
	h.prefs.start(fake.New())
	drainUntil("the window to be registered", func() bool { return h.prefsRef != nil })
	if windows.IsWindowVisible(windows.HWND(h.prefsHWND)) {
		t.Fatal("the window showed during a pointer guard")
	}
	// Closed again before the guard ends, so the restoration leaves it hidden.
	sendMsg(h.prefsHWND, wmClose, 0, 0)
	drainUntil("the close", func() bool { return !h.prefsRef.intended })
	close(release)
	var err error
	drainUntil("the restoration", func() bool {
		select {
		case err = <-guarded:
			return true
		default:
			return false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if windows.IsWindowVisible(windows.HWND(h.prefsHWND)) {
		t.Fatal("a closed window came back")
	}
}
