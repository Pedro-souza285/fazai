//go:build windows

package winhud

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/uia"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/orchestrator"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

var (
	procPrintWindow   = user32.NewProc("PrintWindow")
	procGetWindowRect = user32.NewProc("GetWindowRect")
)

const rdwUpdateNow = 0x0100

// turnCtl refuses Yolo as the orchestrator does while a turn is active.
type turnCtl struct {
	*fake.Controller
	turn atomic.Bool
}

func (c *turnCtl) UpdateSettings(s core.Settings) error {
	if c.turn.Load() && s.Approvals == core.ApproveYolo && c.Settings().Approvals != core.ApproveYolo {
		return orchestrator.ErrYoloDuringTurn
	}
	return c.Controller.UpdateSettings(s)
}

func windowRect(hwnd uintptr) rect {
	var r rect
	call(procGetWindowRect, hwnd, uintptr(unsafe.Pointer(&r)))
	runtime.KeepAlive(&r)
	return r
}

// printWindow renders the window into memory through WM_PRINT, which display affinity does not
// affect: it is the window's own drawing, not a screen capture.
func printWindow(t *testing.T, hwnd uintptr) *image.NRGBA {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	r := windowRect(hwnd)
	w, h := r.right-r.left, r.bottom-r.top
	screen, _ := call(procGetDC, 0)
	defer call(procReleaseDC, 0, screen)
	mem, _ := call(procCreateCompatibleDC, screen)
	defer call(procDeleteDC, mem)
	bi := bitmapInfo{size: 40, width: w, height: -h, planes: 1, bits: 32}
	var bits unsafe.Pointer
	bmp, _ := call(procCreateDIBSection, mem, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bmp == 0 {
		t.Fatal("no bitmap")
	}
	defer call(procDeleteObject, bmp)
	old, _ := call(procSelectObject, mem, bmp)
	defer call(procSelectObject, mem, old)
	if ok, lastErr := call(procPrintWindow, hwnd, mem, 2); ok == 0 { // PW_RENDERFULLCONTENT
		t.Fatalf("PrintWindow: %v", lastErr)
	}
	call(procGdiFlush)
	src := unsafe.Slice((*byte)(bits), int(w)*int(h)*4)
	img := image.NewNRGBA(image.Rect(0, 0, int(w), int(h)))
	for i := 0; i < len(src); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[i+2], src[i+1], src[i], 0xff
	}
	return img
}

func emitFrame(t *testing.T, scene string, img image.Image) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%sscene=%s output=live scale=1\n%s\n%s\n", uitest.BeginMarker, scene,
		base64.StdEncoding.EncodeToString(buf.Bytes()), uitest.EndMarker)
}

// differing counts pixels of a capture inside r (virtual-screen pixels) that differ from base.
func differing(a, b image.Image, r rect) (n, total int) {
	for y := int(r.top); y < int(r.bottom); y += 2 {
		for x := int(r.left); x < int(r.right); x += 2 {
			p := image.Pt(x, y)
			if !p.In(a.Bounds()) || !p.In(b.Bounds()) {
				continue
			}
			total++
			r1, g1, b1, _ := a.At(x, y).RGBA()
			r2, g2, b2, _ := b.At(x, y).RGBA()
			d := func(u, v uint32) uint32 {
				if u > v {
					return u - v
				}
				return v - u
			}
			if d(r1, r2)+d(g1, g2)+d(b1, b2) > 0x3000 {
				n++
			}
		}
	}
	return n, total
}

// TestLiveSettingsWindow drives the settings window on a real desktop: real clicks and keys from
// "the user", then fazai's own guarded input, captures and the agent's window and UIA tools.
func TestLiveSettingsWindow(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	in := win32.NewInput()
	t.Cleanup(func() { _ = in.ReleaseAll(context.Background()) })
	ctl := &turnCtl{Controller: fake.New()}
	h := New()
	runCtx, stop := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- h.Run(runCtx, ctl) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-ran:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Run did not return")
		}
	})

	h.Show("settings")
	var hwnd uintptr
	sbWaitFor(ctx, t, "the window", func() bool {
		onHUDThread(t, h, func() { hwnd = h.prefsHWND })
		return hwnd != 0 && windows.IsWindowVisible(windows.HWND(hwnd))
	})
	time.Sleep(500 * time.Millisecond)
	on := func(fn func()) {
		t.Helper()
		done := make(chan struct{})
		if err := h.prefs.q.post(func() { defer close(done); fn() }); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("settings thread stuck")
		}
	}
	ctlRect := func(id ctlID) rect {
		var c uintptr
		on(func() { c = h.prefs.view.ctls[id] })
		return windowRect(c)
	}
	center := func(id ctlID) desktop.Point {
		if !id.header() {
			on(func() {
				v := &h.prefs.view
				if pos := reveal(v.scroll, v.viewH, v.layout.rects[id]); pos != v.scroll {
					h.prefs.scrollBody(pos)
				}
			})
			time.Sleep(100 * time.Millisecond)
		}
		r := ctlRect(id)
		return desktop.Point{X: float64(r.left+r.right) / 2, Y: float64(r.top+r.bottom) / 2}
	}
	textOf := func(id ctlID) (s string) {
		on(func() { s = windowTextOf(h.prefs.view.ctls[id]) })
		return s
	}
	visibleCtl := func(id ctlID) (v bool) {
		on(func() { v = shown(h.prefs.view.ctls[id]) })
		return v
	}
	settle := func() { time.Sleep(300 * time.Millisecond) }
	wr := windowRect(hwnd)
	dpi := windowDPI(hwnd)
	sw, _ := call(procGetSystemMetrics, 0)
	shh, _ := call(procGetSystemMetrics, 1)
	t.Logf("screen %dx%d, window %+v, dpi %d, foreground is the window: %v", sw, shh, wr, dpi,
		uintptr(windows.GetForegroundWindow()) == hwnd)
	shot := func() image.Image {
		t.Helper()
		onHUDThread(t, h, func() { call(procSetWindowDisplayAffinity, hwnd, 0) })
		time.Sleep(300 * time.Millisecond)
		s := &win32.Screen{GDIOnly: true}
		c, err := s.Capture(ctx, "")
		s.Close()
		onHUDThread(t, h, func() {
			if err := (win32OverlayPlatform{}).exclude(hwnd); err != nil {
				t.Errorf("exclude again: %v", err)
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		return c.Image
	}
	// frame captures the screen under the window with its exclusion lifted for a moment, since
	// PrintWindow honours the exclusion and draws black. It then repaints the whole window and
	// fails when that changed what was on screen: stale paint left by a layout change.
	frame := func(scene string) {
		t.Helper()
		img := shot()
		r := windowRect(hwnd)
		sub := image.NewNRGBA(image.Rect(0, 0, int(r.right-r.left), int(r.bottom-r.top)))
		for y := range sub.Rect.Dy() {
			for x := range sub.Rect.Dx() {
				sub.Set(x, y, img.At(int(r.left)+x, int(r.top)+y))
			}
		}
		emitFrame(t, scene, sub)
		on(func() {
			call(procRedrawWindow, hwnd, 0, 0, rdwInvalidate|rdwErase|rdwAllChildren|rdwUpdateNow)
		})
		if n, total := differing(img, shot(), r); n > 40 {
			t.Errorf("%s: %d of %d sampled pixels changed on a full repaint: stale paint on screen", scene, n, total)
		}
	}
	if pw := printWindow(t, hwnd); pw.At(pw.Rect.Dx()/2, pw.Rect.Dy()/2) != (color.NRGBA{0, 0, 0, 0xff}) {
		t.Log("PrintWindow drew the excluded window")
	} else {
		t.Log("PrintWindow of the excluded window is black")
	}
	frame("01-open")

	// The agent's window tools.
	wins := win32.NewWindows(nil)
	list, err := wins.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range list {
		if hh, _ := win32.Handle(w.ID); hh == hwnd {
			t.Fatal("the visible settings window is in the agent's window list")
		}
	}
	t.Logf("window list: %d windows, settings not among them", len(list))
	if err := wins.Focus(ctx, fmt.Sprintf("win32:%x", hwnd)); err == nil {
		t.Fatal("the agent's focus tool focused the settings window")
	} else {
		t.Logf("focus refused: %v", err)
	}

	// Make it the foreground as a user would, by clicking its title.
	if err := in.Click(ctx, desktop.Point{X: float64(wr.left+wr.right) / 2, Y: float64(wr.top) + 12}, desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if uintptr(windows.GetForegroundWindow()) != hwnd {
		t.Fatalf("a click on the title did not bring the window forward")
	}
	if _, ok, err := wins.Focused(ctx); err != nil || ok {
		t.Fatalf("Focused reports the settings window: %v, %v", ok, err)
	}
	ax := uia.New(uia.Config{Windows: wins})
	t.Cleanup(func() { _ = ax.Close() })
	if snap, err := ax.Snapshot(ctx, desktop.A11yQuery{}); err == nil {
		t.Fatalf("UIA read the focused settings window: %q %d nodes", snap.Window, len(snap.Nodes))
	} else {
		t.Logf("UIA of the focused window refused: %v", err)
	}
	if snap, err := ax.Snapshot(ctx, desktop.A11yQuery{PID: os.Getpid()}); err == nil {
		t.Fatalf("UIA read fazai's process: %q", snap.Window)
	} else {
		t.Logf("UIA of fazai's pid refused: %v", err)
	}

	// Captures: compare with the window hidden; then a control with the exclusion lifted.
	captureAll := func(gdi bool) image.Image {
		t.Helper()
		s := &win32.Screen{GDIOnly: gdi}
		defer s.Close()
		c, err := s.Capture(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		return c.Image
	}
	setIntended := func(v bool) {
		onHUDThread(t, h, func() {
			if err := h.prefsRef.setIntended(v); err != nil {
				t.Errorf("setIntended(%v): %v", v, err)
			}
		})
		settle()
	}
	for _, gdi := range []bool{false, true} {
		with := captureAll(gdi)
		setIntended(false)
		without := captureAll(gdi)
		setIntended(true)
		n, total := differing(with, without, wr)
		t.Logf("gdi=%v: %d of %d sampled pixels in the window's rect differ between shown and hidden", gdi, n, total)
		if n*50 > total {
			t.Errorf("gdi=%v: the settings window shows in a capture", gdi)
		}
		if gdi {
			continue
		}
		onHUDThread(t, h, func() { call(procSetWindowDisplayAffinity, hwnd, 0) })
		settle()
		exposed := captureAll(gdi)
		onHUDThread(t, h, func() {
			if err := (win32OverlayPlatform{}).exclude(hwnd); err != nil {
				t.Errorf("exclude again: %v", err)
			}
		})
		settle()
		if n, total := differing(exposed, without, wr); n*5 < total {
			t.Errorf("control: without the exclusion only %d of %d differ: the comparison is blind", n, total)
		} else {
			t.Logf("control: without the exclusion %d of %d differ", n, total)
		}
	}
	var captured atomic.Bool
	if err := h.ov.HideForCapture(ctx, func() error {
		captured.Store(true)
		return nil
	}); err != nil || !captured.Load() {
		t.Fatalf("HideForCapture: %v", err)
	}
	// Bring it forward again after the captures.
	if err := in.Click(ctx, desktop.Point{X: float64(wr.left+wr.right) / 2, Y: float64(wr.top) + 12}, desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()

	// The user types a language and presses Enter.
	if err := in.Click(ctx, center(ctlLanguage), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if err := in.Type(ctx, "pt-BR"); err != nil {
		t.Fatal(err)
	}
	if err := in.Keys(ctx, []string{"enter"}); err != nil {
		t.Fatal(err)
	}
	sbWaitFor(ctx, t, "the language saved by Enter", func() bool { return ctl.Settings().Language == "pt-BR" })
	settle()
	frame("02-saved")

	// An invalid follow-up window is refused and kept until Discard.
	before := ctl.Settings()
	if err := in.Click(ctx, center(ctlFollowUp), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if err := in.Keys(ctx, []string{"ctrl", "a"}); err != nil {
		t.Fatal(err)
	}
	if err := in.Type(ctx, "soon"); err != nil {
		t.Fatal(err)
	}
	if err := in.Keys(ctx, []string{"enter"}); err != nil {
		t.Fatal(err)
	}
	settle()
	if !visibleCtl(ctlFailure) || ctl.Settings() != before || !strings.Contains(textOf(ctlFollowUp), "soon") {
		t.Fatalf("invalid follow-up: failure shown %v %q, settings changed %v, field %q", visibleCtl(ctlFailure),
			textOf(ctlFailure), ctl.Settings() != before, textOf(ctlFollowUp))
	}
	t.Logf("invalid follow-up refused: %q", textOf(ctlFailure))
	frame("03-invalid")
	if err := in.Click(ctx, center(ctlDiscard), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if visibleCtl(ctlFailure) || strings.Contains(textOf(ctlFollowUp), "soon") {
		t.Fatalf("Discard kept the failure or the draft: %q", textOf(ctlFollowUp))
	}

	// Yolo during a turn is refused by the controller and shown.
	ctl.turn.Store(true)
	yolo := ctlApprove3
	if err := in.Click(ctx, center(yolo), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if !visibleCtl(ctlYoloWarning) {
		t.Error("no Yolo warning after choosing Yolo")
	}
	frame("04-yolo-draft")
	if err := in.Click(ctx, center(ctlSave), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if ctl.Settings().Approvals == core.ApproveYolo {
		t.Fatal("Yolo was saved during a turn")
	}
	if want := copybook.Text(copybook.YoloRequiresIdle); !strings.Contains(textOf(ctlFailure), want) {
		t.Errorf("failure %q, want %q", textOf(ctlFailure), want)
	}
	frame("05-yolo-refused")
	ctl.turn.Store(false)

	// fazai's own input: the window is gone and unfocused while it runs, and nothing reaches it.
	if err := in.Click(ctx, center(ctlLanguage), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if uintptr(windows.GetForegroundWindow()) != hwnd {
		t.Fatal("the window is not in front before the guard")
	}
	saved := ctl.Settings()
	draftBefore := textOf(ctlLanguage)
	save := center(ctlSave)
	err = h.ov.PassThrough(ctx, func() error {
		if windows.IsWindowVisible(windows.HWND(hwnd)) {
			return fmt.Errorf("the window is visible inside the guard")
		}
		if fg := uintptr(windows.GetForegroundWindow()); fg == hwnd {
			return fmt.Errorf("the window is still the foreground inside the guard")
		}
		if err := in.Type(ctx, "zz"); err != nil {
			return err
		}
		// Save's Alt shortcut rather than Enter: the keys land on whatever has the foreground
		// now, the desktop on this VM, where Enter would open the selected icon.
		if err := in.Keys(ctx, []string{"alt", "s"}); err != nil {
			return err
		}
		return in.Click(ctx, save, desktop.ButtonLeft, 1)
	})
	if err != nil {
		t.Fatal(err)
	}
	settle()
	if !windows.IsWindowVisible(windows.HWND(hwnd)) {
		t.Error("the window did not come back after the guard")
	}
	if uintptr(windows.GetForegroundWindow()) == hwnd {
		t.Error("the window took the foreground back after the guard")
	}
	if got := textOf(ctlLanguage); got != draftBefore || ctl.Settings() != saved {
		t.Errorf("guarded input reached the window: field %q (was %q), settings changed %v", got, draftBefore, ctl.Settings() != saved)
	}
	{
		fg := windows.GetForegroundWindow()
		class := make([]uint16, 256)
		n, _ := windows.GetClassName(fg, &class[0], 256)
		t.Logf("guarded input left it alone; foreground now %#x %q %q", fg, windows.UTF16ToString(class[:n]), windowTextOf(uintptr(fg)))
	}

	// A draft survives close and reopen, and reopening reuses the window. The guarded click
	// may have raised whatever was under the window, so open it again first.
	h.Show("window")
	sbWaitFor(ctx, t, "the window in front again", func() bool { return uintptr(windows.GetForegroundWindow()) == hwnd })
	if err := in.Click(ctx, center(ctlOverlay), desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	settle()
	if fg := windows.GetForegroundWindow(); uintptr(fg) != hwnd {
		class := make([]uint16, 256)
		n, _ := windows.GetClassName(fg, &class[0], 256)
		t.Fatalf("a click on the window did not bring it forward: foreground %#x %q %q", fg,
			windows.UTF16ToString(class[:n]), windowTextOf(uintptr(fg)))
	}
	t.Log("closing with Alt+F4")
	if err := in.Keys(ctx, []string{"alt", "f4"}); err != nil {
		t.Fatal(err)
	}
	settle()
	if windows.IsWindowVisible(windows.HWND(hwnd)) || !windows.IsWindow(windows.HWND(hwnd)) {
		t.Fatal("Alt+F4 did not hide the window, or destroyed it")
	}
	t.Log("reopening")
	h.Show("window")
	sbWaitFor(ctx, t, "the reopened window", func() bool { return windows.IsWindowVisible(windows.HWND(hwnd)) })
	var again uintptr
	onHUDThread(t, h, func() { again = h.prefsHWND })
	if again != hwnd {
		t.Error("reopening made another window")
	}
	var dirty bool
	on(func() { dirty = h.prefs.model.View().Dirty })
	if !dirty {
		t.Error("the draft did not survive close")
	}
	settle()
	t.Log("reopened")
	frame("06-reopened")

	// The smallest size the window allows, and 800x600 at most.
	call(procSetWindowPos, hwnd, 0, 0, 0, 380, 360, swpNoZOrder|swpNoActivate)
	settle()
	frame("07-small")
	call(procSetWindowPos, hwnd, 0, 0, 0, 800, 600, swpNoZOrder|swpNoActivate)
	settle()
	frame("08-800x600")
}

var (
	procGetMenuItemCount = user32.NewProc("GetMenuItemCount")
	procGetMenuStringW   = user32.NewProc("GetMenuStringW")
	procGetMenuItemRect  = user32.NewProc("GetMenuItemRect")
)

// TestLiveTrayOpensTheSettingsWindow opens the tray menu as the taskbar does and clicks Open
// fazai with the real pointer: the settings window comes up.
func TestLiveTrayOpensTheSettingsWindow(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	in := win32.NewInput()
	t.Cleanup(func() { _ = in.ReleaseAll(context.Background()) })
	h := New()
	errc := make(chan error, 1)
	go func() { errc <- h.Run(ctx, fake.New()) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-errc:
		case <-time.After(10 * time.Second):
			t.Error("Run did not return")
		}
	})
	var w *winTray
	sbWaitFor(ctx, t, "the tray", func() bool {
		traysMu.Lock()
		defer traysMu.Unlock()
		for _, w = range trayByHandle {
		}
		return w != nil && trayIconInstalled(w) == nil
	})
	var menu uintptr
	asked := time.Time{}
	sbWaitFor(ctx, t, "the tray menu", func() bool {
		if w.scanMenus() == menuShown {
			menu, _ = call(procFindWindowExW, 0, 0, menuClassAtom, 0)
			return menu != 0
		}
		if time.Since(asked) > 500*time.Millisecond {
			asked = time.Now()
			if err := w.post(wmTrayCallback, 0, trayIconID<<16|wmContextMenu); err != nil {
				t.Fatal(err)
			}
		}
		return false
	})
	const mnGetHMenu, mfByPosition = 0x01E1, 0x0400
	hmenu := sendMsg(menu, mnGetHMenu, 0, 0)
	n, _ := call(procGetMenuItemCount, hmenu)
	item := -1
	var labels []string
	for i := range int(int32(n)) {
		buf := make([]uint16, 128)
		call(procGetMenuStringW, hmenu, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), mfByPosition)
		label := strings.ReplaceAll(windows.UTF16ToString(buf), "&", "")
		labels = append(labels, label)
		if label == copybook.Text(copybook.TrayOpen) {
			item = i
		}
	}
	t.Logf("tray menu: %q", labels)
	if item < 0 {
		t.Fatal("no Open fazai in the tray menu")
	}
	var r rect
	if ok, lastErr := call(procGetMenuItemRect, 0, hmenu, uintptr(item), uintptr(unsafe.Pointer(&r))); ok == 0 {
		t.Fatal(lastErr)
	}
	if err := in.Click(ctx, desktop.Point{X: float64(r.left+r.right) / 2, Y: float64(r.top+r.bottom) / 2}, desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	sbWaitFor(ctx, t, "the settings window", func() bool {
		var hwnd uintptr
		onHUDThread(t, h, func() { hwnd = h.prefsHWND })
		return hwnd != 0 && windows.IsWindowVisible(windows.HWND(hwnd))
	})
}
