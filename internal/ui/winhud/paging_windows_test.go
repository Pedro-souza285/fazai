//go:build windows

package winhud

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

func TestWheelDeltaIsSigned(t *testing.T) {
	up, down := int16(120), int16(-120)
	for _, d := range []int16{up, down} {
		wp := uintptr(uint32(uint16(d))<<16 | 0x0008) // MK_CONTROL in the low word
		if got := wheelDelta(wp); got != int(d) {
			t.Errorf("delta %d, want %d", got, d)
		}
	}
}

func TestPageMessagesReachOnlyTheLoop(t *testing.T) {
	type input struct {
		k pointerKind
		x int
	}
	var got []input
	sink := func(k pointerKind, x, _ int, _ uint32) { got = append(got, input{k, x}) }
	notch := uintptr(wheelNotch) << 16

	passive := &hudWindow{role: rolePassive, in: sink, through: true}
	for _, id := range []uintptr{0, pageKeyBase, pageKeyBase + 1, pageKeyBase + 2} {
		if _, ok := passive.message(wmHotkey, id, 0); !ok {
			t.Errorf("WM_HOTKEY %d went to DefWindowProc", id)
		}
	}
	button := &hudWindow{role: roleInteractive, in: sink}
	button.message(wmMouseWheel, notch, 0)
	button.through = true
	button.message(wmMouseWheel, notch, 0) // a pointer guard holds it
	want := []input{{pointerPageKey, int(pageKeyPrevious)}, {pointerPageKey, int(pageKeyNext)}, {pointerWheel, wheelNotch}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPageKeysOfADestroyedWindow(t *testing.T) {
	w := &hudWindow{role: rolePassive}
	if err := w.registerPageKey(pageKeyNext); err == nil {
		t.Error("registered a shortcut to no window")
	}
	if err := w.unregisterPageKey(pageKeyNext); err != nil {
		t.Errorf("release after the window: %v", err)
	}
}

// pagedCtl asks one question with a long command; nothing else ever happens.
type pagedCtl struct {
	*fake.Controller
	st      core.Status
	answers chan loopAnswer
}

func (c *pagedCtl) Status() core.Status { return c.st }

func (c *pagedCtl) Answer(id string, allow bool) {
	select {
	case c.answers <- loopAnswer{id, allow}:
	default:
	}
}

// pageKeysFree reports whether both chords can be registered now, by registering them to this
// thread and giving them back.
func pageKeysFree() (bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	free := true
	for k, b := range pageBindings {
		id := uintptr(0x100 + k)
		// ABI: RegisterHotKey(HWND NULL, int id, UINT, UINT) registers to the calling thread.
		r, lastErr := call(procRegisterHotKey, 0, id, uintptr(b.mods), uintptr(b.vk))
		if r == 0 {
			if !errors.Is(lastErr, windows.ERROR_HOTKEY_ALREADY_REGISTERED) {
				return false, failed("probe "+b.chord, lastErr)
			}
			free = false
			continue
		}
		if r, lastErr := call(procUnregisterHotKey, 0, id); r == 0 {
			return false, failed("release the probe of "+b.chord, lastErr)
		}
	}
	return free, nil
}

// TestLivePaging reads a long question through on a real desktop with the real shortcuts and
// button: they are registered only while it shows, gone inside a guard, never move the
// foreground and never answer; Allow appears after the last page and answers by click.
func TestLivePaging(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	if free, err := pageKeysFree(); err != nil || !free {
		t.Fatalf("the shortcuts are taken before the HUD runs: free %v, %v", free, err)
	}
	in := win32.NewInput()
	t.Cleanup(func() {
		if err := in.ReleaseAll(context.Background()); err != nil {
			t.Errorf("release all: %v", err)
		}
	})
	st := pagedWaiting("live")
	st.Pending.Expires = time.Now().Add(10 * time.Minute)
	ctl := &pagedCtl{Controller: fake.New(), st: st, answers: make(chan loopAnswer, 8)}
	h := New()
	runCtx, stop := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- h.Run(runCtx, ctl) }()
	stopped := false
	finish := func() {
		if stopped {
			return
		}
		stopped = true
		stop()
		select {
		case err := <-ran:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Run did not return")
		}
	}
	t.Cleanup(finish)

	type state struct {
		page      int
		confirmed bool
		held      [pageKeys]bool
		// fresh: the input clock is past every edge input is checked against, so what is sent
		// now cannot share a tick with one and be dropped as stale.
		fresh bool
	}
	look := func() (s state) {
		onHUDThread(t, h, func() {
			if l := h.loop; l != nil && l.frame != nil {
				edge := max(l.inputSince, l.pages.since)
				for _, tg := range l.targets {
					edge = max(edge, tg.since)
				}
				s = state{
					page: l.frame.Page, confirmed: l.pages.confirmed == l.frame, held: l.pages.held,
					fresh: l.plat.inputClock() > edge,
				}
			}
		})
		return s
	}
	waitPage := func(n int) {
		t.Helper()
		sbWaitFor(ctx, t, fmt.Sprintf("page %d confirmed on screen", n), func() bool {
			s := look()
			return s.page == n && s.confirmed && s.fresh
		})
	}
	button := func(a Action) (sbButton, sbSnap, bool) {
		s := sbTakeSnap(ctx, t, h)
		for _, b := range s.buttons {
			if b.t.Action == a {
				return b, s, true
			}
		}
		return sbButton{}, s, false
	}

	waitPage(1)
	if s := look(); s.held != bothKeys {
		t.Fatalf("shortcuts %v while the question shows", s.held)
	}
	if free, err := pageKeysFree(); err != nil || free {
		t.Fatalf("the shortcuts are not registered: free %v, %v", free, err)
	}
	fg := windows.GetForegroundWindow()
	next, prev := []string{"ctrl", "alt", "pagedown"}, []string{"ctrl", "alt", "pageup"}
	if err := in.Keys(ctx, next); err != nil {
		t.Fatal(err)
	}
	waitPage(2)
	if err := in.Keys(ctx, prev); err != nil {
		t.Fatal(err)
	}
	waitPage(1)

	for name, guard := range map[string]func(context.Context, func() error) error{
		"capture": h.Overlay().HideForCapture, "pointer": h.Overlay().PassThrough,
	} {
		if err := guard(ctx, func() error {
			free, err := pageKeysFree()
			if err == nil && !free {
				err = errors.New("the shortcuts are still registered")
			}
			return err
		}); err != nil {
			t.Fatalf("inside the %s guard: %v", name, err)
		}
		sbWaitFor(ctx, t, "the shortcuts back after the "+name+" guard", func() bool {
			s := look()
			return s.held == bothKeys && s.fresh
		})
	}

	page := 1
	for {
		b, s, ok := button(ActionNext)
		if !ok {
			break
		}
		if _, _, early := button(ActionAllow); early {
			t.Fatalf("Allow offered on page %d", page)
		}
		if err := in.Click(ctx, s.center(b), desktop.ButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		page++
		waitPage(page)
	}
	var allow sbButton
	var s sbSnap
	sbWaitFor(ctx, t, "Allow after the last page", func() (ok bool) {
		allow, s, ok = button(ActionAllow)
		return ok && look().fresh
	})
	if err := in.Keys(ctx, next); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	select {
	case a := <-ctl.answers:
		t.Fatalf("paging answered %+v", a)
	default:
	}
	if now := windows.GetForegroundWindow(); now != fg {
		t.Fatalf("paging moved the foreground from %x to %x", fg, now)
	}
	if err := in.Click(ctx, s.center(allow), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-ctl.answers:
		if a != (loopAnswer{"live", true}) {
			t.Fatalf("answered %+v", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a click on Allow did not answer")
	}
	finish()
	if free, err := pageKeysFree(); err != nil || !free {
		t.Fatalf("the shortcuts outlived the HUD: free %v, %v", free, err)
	}
}
