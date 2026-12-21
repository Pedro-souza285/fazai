//go:build windows

package winhud

import (
	"context"
	"errors"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

// These tests make real hidden and shown HUD windows on the test machine's desktop. They
// inject no input and capture nothing.

func TestLoopABIStructSizes(t *testing.T) {
	ptr := unsafe.Sizeof(uintptr(0))
	want := map[string][2]uintptr{ // 32-bit, 64-bit
		"MSG":             {28, 48},
		"WNDCLASSEXW":     {48, 80},
		"TRACKMOUSEEVENT": {16, 24},
	}
	got := map[string]uintptr{
		"MSG":             unsafe.Sizeof(msg{}),
		"WNDCLASSEXW":     unsafe.Sizeof(wndClassEx{}),
		"TRACKMOUSEEVENT": unsafe.Sizeof(trackMouseEvent{}),
	}
	i := 0
	if ptr == 8 {
		i = 1
	}
	for name, w := range want {
		if got[name] != w[i] {
			t.Errorf("%s is %d bytes, want %d", name, got[name], w[i])
		}
	}
}

func TestPointerCoordinatesAreSigned(t *testing.T) {
	x, y := int16(-5), int16(-7) // variables: a negative constant cannot convert to uint16
	lp := uintptr(uint32(uint16(x)) | uint32(uint16(y))<<16)
	if lowX(lp) != -5 || lowY(lp) != -7 {
		t.Fatalf("(%d, %d), want (-5, -7)", lowX(lp), lowY(lp))
	}
}

// onHUDThread runs fn on the HUD's UI thread and waits for it, or for the HUD to stop.
func onHUDThread(t *testing.T, h *HUD, fn func()) {
	t.Helper()
	done := make(chan struct{})
	if err := h.q.post(func() { fn(); close(done) }); err != nil {
		t.Fatalf("post: %v", err)
	}
	select {
	case <-done:
	case <-h.q.done():
		t.Fatal("the HUD stopped before running a posted function")
	case <-time.After(5 * time.Second):
		t.Fatal("the UI thread did not run a posted function")
	}
}

func isHUDWindow(h uintptr) bool { return windows.IsWindow(windows.HWND(h)) }

// This test shows real windows, so it runs only where live tests may (Windows Sandbox or a
// disposable VM with the opt-in), although it injects no input.
func TestRunShowsAQuestionWithoutActivationAndCleansUp(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatal(err)
	}
	h := New()
	if h.ovErr != nil {
		t.Fatal(h.ovErr)
	}
	fc := fake.New()
	fc.Speed = 0
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- h.Run(ctx, fc) }()
	// On every path, Fatal included: unblock the fake, stop the HUD and wait for Run.
	returned := false
	t.Cleanup(func() {
		fc.Cancel()
		cancel()
		if returned {
			return
		}
		select {
		case <-errc:
		case <-time.After(10 * time.Second):
			t.Error("Run did not return during cleanup")
		}
	})

	fg := uintptr(windows.GetForegroundWindow())
	fc.Submit("star it")
	var handles []uintptr
	var allow *target
	deadline := time.Now().Add(5 * time.Second)
	for allow == nil {
		if time.Now().After(deadline) {
			t.Fatal("the question never reached the HUD")
		}
		time.Sleep(10 * time.Millisecond)
		onHUDThread(t, h, func() {
			for _, tg := range h.loop.targets {
				if tg.inUse && tg.t.Action == ActionAllow {
					allow = tg
				}
			}
			handles = handles[:0]
			handles = append(handles, h.loop.passive.ops.handle())
			for _, tg := range h.loop.targets {
				handles = append(handles, tg.ops.handle())
			}
		})
	}
	onHUDThread(t, h, func() {
		pw := h.loop.passive.ops.(*hudWindow)
		ex, err := pw.exStyle()
		if err != nil {
			t.Error(err)
		}
		if ex&(wsExLayered|wsExTransparent|wsExNoActivate|wsExTopmost|wsExToolWindow) != wsExLayered|wsExTransparent|wsExNoActivate|wsExTopmost|wsExToolWindow {
			t.Errorf("capsule style %#x", ex)
		}
		aw := allow.ops.(*hudWindow)
		if ex, err := aw.exStyle(); err != nil || ex&wsExTransparent != 0 || ex&wsExNoActivate == 0 {
			t.Errorf("Allow window style %#x (%v): it must take clicks without activating", ex, err)
		}
		if !windows.IsWindowVisible(pw.hwnd) {
			t.Error("capsule not visible with a question pending")
		}
	})
	if now := uintptr(windows.GetForegroundWindow()); now != fg {
		for _, hw := range handles {
			if now == hw {
				t.Fatal("a HUD window took the foreground")
			}
		}
	}
	fc.Cancel()
	cancel()
	select {
	case err := <-errc:
		returned = true
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	for _, hw := range handles {
		if isHUDWindow(hw) {
			t.Fatal("a HUD window outlived Run")
		}
	}
	if err := h.q.post(func() {}); !errors.Is(err, errQueueClosed) {
		t.Fatalf("post after Run: %v", err)
	}
	if err := h.Run(context.Background(), fc); err == nil {
		t.Fatal("a HUD ran twice")
	}
}

func TestRunAfterCancellationReleasesWaiters(t *testing.T) {
	h := New()
	if h.ovErr != nil {
		t.Fatal(h.ovErr)
	}
	ran := false
	if err := h.q.post(func() { ran = true }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.Run(ctx, fake.New()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h.q.done():
	default:
		t.Fatal("waiters were not released")
	}
	if ran {
		t.Fatal("queued work ran without a UI thread")
	}
	h.Show("hud") // safe after the HUD stopped
}

func TestRunWithoutControllerFails(t *testing.T) {
	h := New()
	var ctl core.Controller
	if err := h.Run(context.Background(), ctl); err == nil {
		t.Fatal("ran without a controller")
	}
}
