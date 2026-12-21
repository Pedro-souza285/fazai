package win32

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/takeover"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

// Messages report the generic modifier keys, not the left/right ones fazai sends.
const (
	wmVKShift   = 0x10
	wmVKControl = 0x11

	takeoverWait = 5 * time.Second // to report healthy, and to stop
	maxWheelMsgs = 16              // two notches arrive as one or a few WM_MOUSEWHEELs
)

// watchTakeover runs the real takeover hooks until the returned stop is called (or the test
// ends) and returns once they report healthy. The test fails if they never get healthy, fault,
// end early, or stop with anything but context.Canceled. stop returns what they saw as physical.
func watchTakeover(t *testing.T, parent context.Context) (stop func() []takeover.Event) {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	var (
		mu       sync.Mutex
		physical []takeover.Event
	)
	healthy := make(chan struct{}, 1)
	faults := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- takeover.New().Run(ctx, func(e takeover.Event) {
			mu.Lock()
			physical = append(physical, e)
			mu.Unlock()
		}, func(h takeover.Health) {
			switch {
			case h.Fault != "":
				select {
				case faults <- fmt.Sprintf("%+v", h):
				default:
				}
			case h.OK():
				select {
				case healthy <- struct{}{}:
				default:
				}
			}
		})
	}()
	var (
		once sync.Once
		seen []takeover.Event
	)
	stop = func() []takeover.Event {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != context.Canceled {
					t.Errorf("takeover stopped with %v, want exactly context.Canceled", err)
				}
			case <-time.After(takeoverWait):
				t.Errorf("takeover did not stop within %s", takeoverWait)
			}
			select {
			case f := <-faults:
				t.Errorf("takeover reported a fault: %s", f)
			default:
			}
			mu.Lock()
			seen = append([]takeover.Event(nil), physical...)
			mu.Unlock()
		})
		return seen
	}
	t.Cleanup(func() { stop() })
	select {
	case <-healthy:
	case f := <-faults:
		t.Fatalf("takeover reported a fault before getting healthy: %s", f)
	case err := <-done:
		t.Fatalf("takeover ended before getting healthy: %v", err)
	case <-time.After(takeoverWait):
		t.Fatalf("takeover did not report healthy within %s", takeoverWait)
	}
	return stop
}

// TestSandboxInput drives fazai's own test window with every Input method and checks the window
// received exactly what was sent, while the takeover hooks see none of it as physical input. It
// runs only inside Windows Sandbox with FAZAI_LIVE_WIN32_INPUT=1: input never reaches the user's
// own desktop.
func TestSandboxInput(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := EnableDPIAwareness(); err != nil {
		t.Fatalf("per-monitor DPI awareness: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if d, ok := t.Deadline(); ok {
		var stop context.CancelFunc
		ctx, stop = context.WithDeadline(ctx, d.Add(-5*time.Second))
		defer stop()
	}

	w, err := wintest.Open("fazai input test", 100, 100, 900, 600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Errorf("close test window: %v", err)
		}
	})

	// Takeover watches the whole run: fazai's SendInput is injected, so nothing may be reported.
	stopTakeover := watchTakeover(t, ctx)

	in := NewInput()
	defer func() {
		if err := in.ReleaseAll(context.Background()); err != nil {
			t.Errorf("release all: %v", err)
		}
	}()
	wins := NewWindows(in)
	id := formatID(w.Hwnd)
	if err := wins.Focus(ctx, id); err != nil {
		t.Fatalf("focus own window: %v", err)
	}
	if fw, ok, err := wins.Focused(ctx); err != nil || !ok || fw.ID != id {
		t.Fatalf("focused = %+v %v %v, want %s", fw, ok, err, id)
	}

	at := func(cx, cy int) desktop.Point {
		return desktop.Point{X: float64(w.OriginX + cx), Y: float64(w.OriginY + cy)}
	}
	expect := func(what string, ok func(wintest.Event) bool) wintest.Event {
		t.Helper()
		e, err := w.Wait(3*time.Second, ok)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return e
	}
	is := func(msg uint32, x, y int) func(wintest.Event) bool {
		return func(e wintest.Event) bool { return e.Msg == msg && e.X == x && e.Y == y }
	}

	w.Drain()
	if err := in.Click(ctx, at(200, 150), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	expect("left down at (200,150)", is(wintest.WMLButtonDown, 200, 150))
	expect("left up at (200,150)", is(wintest.WMLButtonUp, 200, 150))

	if err := in.Click(ctx, at(300, 200), desktop.ButtonLeft, 2); err != nil {
		t.Fatal(err)
	}
	expect("double click at (300,200)", is(wintest.WMLButtonDblClk, 300, 200))

	if err := in.Click(ctx, at(320, 220), desktop.ButtonRight, 1); err != nil {
		t.Fatal(err)
	}
	expect("right down", is(wintest.WMRButtonDown, 320, 220))

	w.Drain()
	if err := in.Drag(ctx, at(100, 100), at(400, 300)); err != nil {
		t.Fatal(err)
	}
	expect("drag press", is(wintest.WMLButtonDown, 100, 100))
	expect("drag move", func(e wintest.Event) bool { return e.Msg == wintest.WMMouseMove && e.WParam&1 != 0 })
	expect("drag release", is(wintest.WMLButtonUp, 400, 300))

	w.Drain()
	if err := in.Scroll(ctx, at(250, 250), 0, 2); err != nil {
		t.Fatal(err)
	}
	total := 0
	for i := 0; total > -240 && i < maxWheelMsgs; i++ {
		e := expect("wheel", func(e wintest.Event) bool { return e.Msg == wintest.WMMouseWheel })
		total += int(int16(e.WParam >> 16))
	}
	if total != -240 {
		t.Errorf("wheel total %d, want -240 (two notches down)", total)
	}

	w.Drain()
	text := "Olá, 世界 🙂\tok\n"
	if err := in.Type(ctx, text); err != nil {
		t.Fatal(err)
	}
	want := utf16.Encode([]rune("Olá, 世界 🙂\tok\r"))
	var units []uint16
	for len(units) < len(want) {
		e := expect("typed character", func(e wintest.Event) bool { return e.Msg == wintest.WMChar })
		units = append(units, uint16(e.WParam))
	}
	if got := string(utf16.Decode(units)); got != string(utf16.Decode(want)) {
		t.Errorf("typed %q, want %q", got, string(utf16.Decode(want)))
	}

	w.Drain()
	if err := in.Keys(ctx, []string{"ctrl", "shift", "a"}); err != nil {
		t.Fatal(err)
	}
	expect("ctrl down", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyDown && e.WParam == wmVKControl })
	expect("shift down", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyDown && e.WParam == wmVKShift })
	expect("a down", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyDown && e.WParam == 'A' })
	expect("ctrl up last", func(e wintest.Event) bool { return e.Msg == wintest.WMKeyUp && e.WParam == wmVKControl })

	if err := in.Move(ctx, desktop.Point{X: -100000, Y: -100000}); !errors.Is(err, desktop.ErrOffscreen) {
		t.Errorf("offscreen move: %v, want ErrOffscreen", err)
	}

	in2, cp := ProbeCapabilities(ctx)
	if in2 != nil || cp != nil {
		t.Errorf("probe on the Sandbox desktop: input %v, capture %v", in2, cp)
	}

	// Injected events reach the hooks as they are inserted; a short settle covers the hook
	// thread's queue before it stops.
	if err := sleep(ctx, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := stopTakeover(); len(got) > 0 {
		t.Errorf("takeover reported fazai's own input as physical: %v", got)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := wins.Focus(ctx, id); err == nil {
		t.Error("focused a closed window")
	}
}
