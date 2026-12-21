//go:build windows

package winhud

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/win32"
	"github.com/nathabonfim59/fazai/internal/winsys/wintest"
)

// The live HUD test injects real input, so it runs only where wintest.RequireLiveInput allows it:
// inside Windows Sandbox or a disposable test VM an administrator marked as such, and only with
// the live-input opt-in (scripts/windows-sandbox sets it inside the Sandbox). Everywhere else it
// skips. The window it clicks belongs to a helper process, the test binary itself rerun as
// TestSandboxHUDTarget, so pass-through is proven across processes. Captures stay in memory:
// nothing is written to disk.

const (
	sbTargetEnv     = "FAZAI_HUD_TARGET"      // "1" in the helper process only
	sbTargetRectEnv = "FAZAI_HUD_TARGET_RECT" // x,y,w,h of the helper's window, device pixels
	sbTargetPrefix  = "fazai-target "
	sbTargetLife    = 2 * time.Minute // the helper ends on its own after this, whatever the parent does
	sbWait          = 20 * time.Second
)

// TestSandboxHUDTarget is the helper process: a plain window that reports every left press as
// screen coordinates on stdout until stdin closes or sbTargetLife passes.
func TestSandboxHUDTarget(t *testing.T) {
	wintest.RequireLiveInput(t)
	if os.Getenv(sbTargetEnv) != "1" {
		t.Skip("helper for TestSandboxHUD, which starts it")
	}
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatalf("per-monitor DPI awareness: %v", err)
	}
	var x, y, w, h int
	if _, err := fmt.Sscanf(os.Getenv(sbTargetRectEnv), "%d,%d,%d,%d", &x, &y, &w, &h); err != nil {
		t.Fatalf("target rectangle %q: %v", os.Getenv(sbTargetRectEnv), err)
	}
	win, err := wintest.Open("fazai hud target", x, y, w, h)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := win.Close(); err != nil {
			t.Errorf("close the target window: %v", err)
		}
	}()
	stop := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin) // the parent closing stdin ends the helper
		close(stop)
	}()
	fmt.Printf("%sready %x %d %d\n", sbTargetPrefix, win.Hwnd, win.OriginX, win.OriginY)
	life := time.NewTimer(sbTargetLife)
	defer life.Stop()
	for {
		select {
		case e, ok := <-win.Events:
			if !ok {
				t.Error("the target window stopped reporting")
				return
			}
			if e.Msg == wintest.WMLButtonDown {
				fmt.Printf("%sdown %d %d\n", sbTargetPrefix, win.OriginX+e.X, win.OriginY+e.Y)
			}
		case <-stop:
			return
		case <-life.C:
			t.Error("the parent never released the helper")
			return
		}
	}
}

// sbTarget is the helper process seen from the test.
type sbTarget struct {
	lines   chan string // closed when the helper's output ends
	scanErr error       // why reading the output stopped; read after the reader ended
	hwnd    windows.HWND

	// client is the window's client origin on screen: from there to the window's edge is the
	// window's plain background.
	client desktop.Point
}

// sbStartTarget runs the helper with its window over r and waits until it is ready. Cleanup ends
// it: stdin closes, a helper that does not exit within 15 s is killed through its process and
// waited for (bounded), and the output reader is joined.
func sbStartTarget(ctx context.Context, t *testing.T, r desktop.Rect) *sbTarget {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSandboxHUDTarget$", "-test.v", "-test.count=1", "-test.timeout=3m")
	cmd.Env = append(os.Environ(), sbTargetEnv+"=1",
		fmt.Sprintf("%s=%d,%d,%d,%d", sbTargetRectEnv, int(r.X), int(r.Y), int(r.W), int(r.H)))
	cmd.WaitDelay = 5 * time.Second
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	p := &sbTarget{lines: make(chan string, 256)}
	scanned := make(chan struct{})
	go func() {
		defer close(scanned)
		defer close(p.lines)
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			if s, ok := strings.CutPrefix(sc.Text(), sbTargetPrefix); ok {
				select {
				case p.lines <- s:
				default: // a stuck test must not block the helper's output
				}
			}
		}
		p.scanErr = sc.Err()
		// A reader that stopped early must not leave the helper blocked writing.
		_ = pr.CloseWithError(errors.New("winhud: the target output reader stopped"))
	}()
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		<-scanned
		t.Fatalf("start the target helper: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		waited := make(chan error, 1)
		go func() { waited <- cmd.Wait() }()
		select {
		case err := <-waited:
			if err != nil {
				t.Errorf("target helper: %v", err)
			}
		case <-time.After(15 * time.Second):
			if err := cmd.Process.Kill(); err != nil {
				t.Errorf("kill the target helper: %v", err)
			}
			select {
			case <-waited:
				t.Error("the target helper did not exit; killed it")
			case <-time.After(10 * time.Second):
				t.Error("the target helper outlived its kill")
			}
		}
		_ = pw.Close() // ends the reader once the helper's output is copied
		select {
		case <-scanned:
			if p.scanErr != nil {
				t.Errorf("read the target helper's output: %v", p.scanErr)
			}
		case <-time.After(5 * time.Second):
			t.Error("the target output reader did not end")
		}
	})
	line := p.next(t, 30*time.Second)
	var h uintptr
	var ox, oy int
	if _, err := fmt.Sscanf(line, "ready %x %d %d", &h, &ox, &oy); err != nil || h == 0 {
		t.Fatalf("target helper said %q: %v", line, err)
	}
	p.hwnd = windows.HWND(h)
	p.client = desktop.Point{X: float64(ox), Y: float64(oy)}
	return p
}

func (p *sbTarget) next(t *testing.T, d time.Duration) string {
	t.Helper()
	s, err := p.nextErr(d)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (p *sbTarget) nextErr(d time.Duration) (string, error) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case s, ok := <-p.lines:
		if !ok {
			return "", errors.New("the target helper ended early")
		}
		return s, nil
	case <-timer.C:
		return "", fmt.Errorf("the target helper said nothing for %s", d)
	}
}

// waitDown waits for a press at at (±1 px for rounding). It returns an error rather than failing
// the test, so a guard's callback can use it and still return.
func (p *sbTarget) waitDown(at desktop.Point, d time.Duration) error {
	deadline := time.Now().Add(d)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return fmt.Errorf("the target received no press at %v", at)
		}
		line, err := p.nextErr(left)
		if err != nil {
			return fmt.Errorf("waiting for a press at %v: %w", at, err)
		}
		var x, y float64
		if _, err := fmt.Sscanf(line, "down %f %f", &x, &y); err == nil &&
			math.Abs(x-at.X) <= 1 && math.Abs(y-at.Y) <= 1 {
			return nil
		}
	}
}

// noDown fails if the target receives a press, or ends, within d.
func (p *sbTarget) noDown(t *testing.T, d time.Duration) {
	t.Helper()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case s, ok := <-p.lines:
		if !ok {
			t.Fatal("the target helper ended early")
		}
		t.Fatalf("the target received %q, want nothing", s)
	case <-timer.C:
	}
}

// drain discards what the helper reported so far; it returns at once when the output ended.
func (p *sbTarget) drain() {
	for {
		select {
		case _, ok := <-p.lines:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// sbSnap is a copy of the UI thread's state, taken on that thread.
type sbSnap struct {
	shown        bool
	ox, oy, w, h int    // the capsule's device origin and size
	work         pxRect // the work area the capsule is placed in, device pixels
	passive      windows.HWND
	buttons      []sbButton // in use
	surfaces     []windows.HWND
	inputAllowed bool
	inputGen     uint64
}

type sbButton struct {
	t    Target
	at   pxRect
	hwnd windows.HWND
}

func (s sbSnap) center(b sbButton) desktop.Point {
	return desktop.Point{X: float64(s.ox + (b.at.x0+b.at.x1)/2), Y: float64(s.oy + (b.at.y0+b.at.y1)/2)}
}

func (s sbSnap) allow() (sbButton, bool) {
	for _, b := range s.buttons {
		if b.t.Action == ActionAllow {
			return b, true
		}
	}
	return sbButton{}, false
}

// capsuleMark is a capsule pixel on no button: the middle of its left cap.
func (s sbSnap) capsuleMark() desktop.Point {
	return desktop.Point{X: float64(s.ox + s.h/2), Y: float64(s.oy + s.h/2)}
}

func (s sbSnap) onButton(p desktop.Point) bool {
	x, y := int(p.X)-s.ox, int(p.Y)-s.oy
	for _, b := range s.buttons {
		if x >= b.at.x0-2 && x < b.at.x1+2 && y >= b.at.y0-2 && y < b.at.y1+2 {
			return true
		}
	}
	return false
}

// samePlace reports whether two snapshots show the capsule and its buttons in the same place.
func (s sbSnap) samePlace(o sbSnap) bool {
	if s.shown != o.shown || s.ox != o.ox || s.oy != o.oy || s.w != o.w || s.h != o.h || len(s.buttons) != len(o.buttons) {
		return false
	}
	for i := range s.buttons {
		if s.buttons[i].t != o.buttons[i].t || s.buttons[i].at != o.buttons[i].at {
			return false
		}
	}
	return true
}

// otherVisible returns a visible surface that is neither the capsule nor a button: an
// annotation or pulse window.
func (s sbSnap) otherVisible() windows.HWND {
	for _, hw := range s.surfaces {
		if hw == s.passive {
			continue
		}
		button := false
		for _, b := range s.buttons {
			button = button || b.hwnd == hw
		}
		if !button && windows.IsWindowVisible(hw) {
			return hw
		}
	}
	return 0
}

func sbTakeSnap(ctx context.Context, t *testing.T, h *HUD) sbSnap {
	t.Helper()
	s, err := sbSnapErr(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sbSnapErr copies the HUD's state through its queue: private fields are read only on the UI
// thread, and the copy comes back on a buffered channel.
func sbSnapErr(ctx context.Context, h *HUD) (sbSnap, error) {
	ch := make(chan sbSnap, 1)
	err := h.q.post(func() {
		var s sbSnap
		if l := h.loop; l != nil {
			if l.frame != nil {
				s.shown, s.w, s.h = true, l.rest.w, l.rest.h
			}
			s.ox, s.oy, s.work = l.ox, l.oy, l.scr.work
			if l.passive != nil && l.passive.ops != nil {
				s.passive = windows.HWND(l.passive.ops.handle())
			}
			for _, tg := range l.targets {
				if tg.inUse && tg.ops != nil {
					s.buttons = append(s.buttons, sbButton{t: tg.t, at: tg.at, hwnd: windows.HWND(tg.ops.handle())})
				}
			}
		}
		if o := h.ov; o != nil {
			for _, r := range o.surfaces {
				if !r.gone && r.ops != nil {
					s.surfaces = append(s.surfaces, windows.HWND(r.ops.handle()))
				}
			}
			s.inputAllowed, s.inputGen = o.inputAllowed(), o.inputGeneration()
		}
		ch <- s
	})
	if err != nil {
		return sbSnap{}, fmt.Errorf("post to the HUD thread: %w", err)
	}
	select {
	case s := <-ch:
		return s, nil
	case <-h.q.done():
		return sbSnap{}, errors.New("the HUD thread stopped")
	case <-ctx.Done():
		return sbSnap{}, fmt.Errorf("the HUD thread did not answer: %w", ctx.Err())
	}
}

func sbWaitFor(ctx context.Context, t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	limit := time.NewTimer(sbWait)
	defer limit.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-limit.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", what, ctx.Err())
		}
	}
}

// sbWaitEvent reads ev until match accepts one.
func sbWaitEvent(ctx context.Context, t *testing.T, ev <-chan core.Event, what string, match func(core.Event) bool) {
	t.Helper()
	limit := time.NewTimer(sbWait)
	defer limit.Stop()
	for {
		select {
		case e, ok := <-ev:
			if !ok {
				t.Fatalf("the event stream ended before %s", what)
			}
			if match(e) {
				return
			}
		case <-limit.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", what, ctx.Err())
		}
	}
}

func sbDrainEvents(ev <-chan core.Event) {
	for {
		select {
		case _, ok := <-ev:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

// sbAffinity reads a window's display affinity.
func sbAffinity(h windows.HWND) (uint32, error) {
	var a uint32
	// ABI: GetWindowDisplayAffinity(HWND, DWORD*) returns BOOL and stores the affinity in the
	// DWORD, Go memory kept alive across the call.
	r, lastErr := call(procGetWindowDisplayAffinity, uintptr(h), uintptr(unsafe.Pointer(&a)))
	runtime.KeepAlive(&a)
	if r == 0 {
		return 0, fmt.Errorf("read the display affinity of %x: %w", h, lastErr)
	}
	return a, nil
}

// sbPixel reads one device pixel of an in-memory capture.
func sbPixel(c desktop.Capture, p desktop.Point) (color.RGBA, error) {
	b := c.Image.Bounds()
	if b.Dx() != int(c.Output.Logical.W) || b.Dy() != int(c.Output.Logical.H) {
		return color.RGBA{}, fmt.Errorf("capture %v is not in device pixels of %v", b, c.Output.Logical)
	}
	x, y := int(p.X-c.Output.Logical.X)+b.Min.X, int(p.Y-c.Output.Logical.Y)+b.Min.Y
	if x < b.Min.X || y < b.Min.Y || x >= b.Max.X || y >= b.Max.Y {
		return color.RGBA{}, fmt.Errorf("%v is outside the capture %v", p, b)
	}
	return c.Image.RGBAAt(x, y), nil
}

func sbNear(a, b color.RGBA) bool {
	d := func(x, y uint8) bool { return int(x)-int(y) <= 8 && int(y)-int(x) <= 8 }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

// sbBackground reads the reference pixel and checks it is the helper's painted background, not
// black: a capture of nothing would make every comparison pass.
func sbBackground(c desktop.Capture, ref desktop.Point) (color.RGBA, error) {
	bg, err := sbPixel(c, ref)
	if err != nil {
		return color.RGBA{}, err
	}
	if int(bg.R)+int(bg.G)+int(bg.B) < 150 {
		return color.RGBA{}, fmt.Errorf("the reference pixel %v at %v is not the target's background", bg, ref)
	}
	return bg, nil
}

// sbButtonAt fails unless b's window is visible and covers p, so a click there is meant for it.
func sbButtonAt(b sbButton, p desktop.Point) error {
	if !windows.IsWindowVisible(b.hwnd) {
		return fmt.Errorf("button window %x is hidden", b.hwnd)
	}
	return sbWindowCovers(b.hwnd, p)
}

func sbWindowCovers(hw windows.HWND, p desktop.Point) error {
	x, y, w, h, err := wintest.Rect(uintptr(hw))
	if err != nil {
		return err
	}
	if p.X < float64(x) || p.Y < float64(y) || p.X >= float64(x+w) || p.Y >= float64(y+h) {
		return fmt.Errorf("%v is outside window %x at %d,%d %dx%d", p, hw, x, y, w, h)
	}
	return nil
}

// sbClearPoints returns two points of the target's client area, far apart, that no fazai pixel can
// cover: inside the work area (no taskbar), clear of the capsule and the annotation by a margin.
// Both must show the same non-black background in a capture before either is trusted.
func sbClearPoints(s sbSnap, client desktop.Point, out desktop.Rect, annot desktop.Rect) ([2]desktop.Point, error) {
	const margin = 24
	isClear := func(p desktop.Point) bool {
		in := func(x0, y0, x1, y1 float64) bool {
			return p.X >= x0-margin && p.X < x1+margin && p.Y >= y0-margin && p.Y < y1+margin
		}
		inWork := p.X >= float64(s.work.x0+margin) && p.X < float64(s.work.x1-margin) &&
			p.Y >= float64(s.work.y0+margin) && p.Y < float64(s.work.y1-margin)
		return inWork && p.X >= client.X+margin && p.Y >= client.Y+margin &&
			p.X < out.X+out.W-margin && p.Y < out.Y+out.H-margin &&
			!in(float64(s.ox), float64(s.oy), float64(s.ox+s.w), float64(s.oy+s.h)) &&
			!in(annot.X, annot.Y, annot.X+annot.W, annot.Y+annot.H)
	}
	var found []desktop.Point
	for y := client.Y + margin; y < out.Y+out.H; y += 16 {
		for x := client.X + margin; x < out.X+out.W; x += 16 {
			if p := (desktop.Point{X: x, Y: y}); isClear(p) {
				found = append(found, p)
			}
		}
	}
	if len(found) < 2 {
		return [2]desktop.Point{}, fmt.Errorf("no clear background point in %v beside the capsule at %d,%d %dx%d", out, s.ox, s.oy, s.w, s.h)
	}
	return [2]desktop.Point{found[0], found[len(found)-1]}, nil
}

// sbRefBackground reads both reference points: they must agree and not be black, or a
// comparison with them proves nothing.
func sbRefBackground(c desktop.Capture, refs [2]desktop.Point) (color.RGBA, error) {
	a, err := sbBackground(c, refs[0])
	if err != nil {
		return color.RGBA{}, err
	}
	b, err := sbBackground(c, refs[1])
	if err != nil {
		return color.RGBA{}, err
	}
	if !sbNear(a, b) {
		return color.RGBA{}, fmt.Errorf("the target background differs: %v at %v, %v at %v", a, refs[0], b, refs[1])
	}
	return a, nil
}

// sbMark is a point that shows one fazai surface's pixels when that surface is captured.
type sbMark struct {
	what string
	p    desktop.Point
	hwnd windows.HWND
}

// sbShowsSurface reports whether a fazai pixel is captured at m or within 2 px of it (a stroke
// may be antialiased or offset by its width).
func sbShowsSurface(c desktop.Capture, m desktop.Point, bg color.RGBA) (bool, error) {
	for dy := -2.0; dy <= 2; dy++ {
		for dx := -2.0; dx <= 2; dx++ {
			got, err := sbPixel(c, desktop.Point{X: m.X + dx, Y: m.Y + dy})
			if err != nil {
				return false, err
			}
			if !sbNear(got, bg) {
				return true, nil
			}
		}
	}
	return false, nil
}

// sbCheckCapture checks a capture: no mark of a surface in hidden shows anything but the
// background. With wantShown, a mark of a surface not in hidden must show the surface: the
// positive control that keeps the check from being vacuous.
func sbCheckCapture(c desktop.Capture, refs [2]desktop.Point, marks []sbMark, hidden map[windows.HWND]bool, wantShown bool) error {
	bg, err := sbRefBackground(c, refs)
	if err != nil {
		return err
	}
	for _, m := range marks {
		if hidden[m.hwnd] {
			got, err := sbPixel(c, m.p)
			if err != nil {
				return err
			}
			if !sbNear(got, bg) {
				return fmt.Errorf("%s at %v shows %v, want the target's %v: a fazai surface was captured", m.what, m.p, got, bg)
			}
			continue
		}
		if wantShown {
			shown, err := sbShowsSurface(c, m.p, bg)
			if err != nil {
				return err
			}
			if !shown {
				return fmt.Errorf("%s at %v shows only the background, but its window is not excluded: the check cannot see it", m.what, m.p)
			}
		}
	}
	return nil
}

// TestSandboxHUD drives the real HUD against the scripted controller with injected input over a
// window of another process, and checks: clicks pass through the capsule's and an annotation's
// pixels; ClearAnnotations clears during an active turn; inside PassThrough a click on Allow
// reaches the target and leaves the approval pending; afterwards a deliberate click on Allow
// allows it without moving the foreground; and captures never contain a fazai surface, by
// exclusion (on screen but not captured) or by hiding. A failed step stops the test before more
// input is injected.
func TestSandboxHUD(t *testing.T) {
	wintest.RequireLiveInput(t)
	if err := win32.EnableDPIAwareness(); err != nil {
		t.Fatalf("per-monitor DPI awareness: %v", err)
	}
	// Registered first, so it runs last: the helper and the HUD are ended by their own cleanups
	// before the context they run under goes.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
	t.Cleanup(cancel)

	scr := &win32.Screen{}
	t.Cleanup(func() {
		if err := scr.Close(); err != nil {
			t.Errorf("close the screen: %v", err)
		}
	})
	in := win32.NewInput()
	t.Cleanup(func() {
		if err := in.ReleaseAll(context.Background()); err != nil {
			t.Errorf("release all: %v", err)
		}
	})
	wins := win32.NewWindows(in)

	ctl := fake.New()
	ctl.Speed = 0.3
	events, unsubscribe := ctl.Subscribe()
	t.Cleanup(unsubscribe)
	h := New()
	ov := h.Overlay()
	runCtx, stopRun := context.WithCancel(ctx)
	ran := make(chan error, 1)
	go func() { ran <- h.Run(runCtx, ctl) }()
	var handles []windows.HWND
	t.Cleanup(func() {
		stopRun()
		ctl.Cancel()
		select {
		case err := <-ran:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Run did not return after cancel")
		}
		for _, hw := range handles {
			if windows.IsWindow(hw) {
				t.Errorf("HUD window %x outlived Run", hw)
			}
		}
	})
	must := func(ok bool) {
		t.Helper()
		if !ok {
			t.FailNow()
		}
	}

	ctl.Submit("star fazai")
	var s sbSnap
	sbWaitFor(ctx, t, "the approval with its Allow button", func() bool {
		s = sbTakeSnap(ctx, t, h)
		_, ok := s.allow()
		return ok && s.shown && ctl.Status().State == core.StateWaiting
	})
	first, _ := s.allow()
	allowAt := s.center(first)
	t.Logf("approval capsule %dx%d at %d,%d; Allow at %v", s.w, s.h, s.ox, s.oy, allowAt)

	outs, err := scr.Outputs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out, ok := desktop.OutputAt(outs, allowAt)
	if !ok {
		t.Fatalf("Allow at %v is on no output %v", allowAt, outs)
	}
	t.Logf("output %s %v scale %v", out.Name, out.Logical, out.Scale)

	// The target covers the whole output under the topmost HUD, so every pass-through click lands
	// on it, in another process.
	tp := sbStartTarget(ctx, t, out.Logical)
	if err := wins.Focus(ctx, "win32:"+strconv.FormatUint(uint64(tp.hwnd), 16)); err != nil {
		t.Fatalf("focus the target: %v", err)
	}
	fg := windows.GetForegroundWindow()
	if fg != tp.hwnd {
		t.Fatalf("foreground %x, want the target %x", fg, tp.hwnd)
	}
	checkForeground := func(t *testing.T, when string) {
		t.Helper()
		if now := windows.GetForegroundWindow(); now != fg {
			t.Fatalf("%s: the foreground moved from %x to %x", when, fg, now)
		}
	}
	// Inside the target's client area, clear of its title bar.
	annot := desktop.Rect{X: tp.client.X + 60, Y: tp.client.Y + 60, W: 200, H: 120}

	must(t.Run("capsule pixels pass clicks through", func(t *testing.T) {
		s = sbTakeSnap(ctx, t, h)
		p := s.capsuleMark()
		if s.onButton(p) {
			t.Fatalf("%v is on a button; the layout changed", p)
		}
		// The point is on the visible capsule window, so the click really crosses it.
		if !windows.IsWindowVisible(s.passive) {
			t.Fatal("the capsule window is hidden")
		}
		if err := sbWindowCovers(s.passive, p); err != nil {
			t.Fatal(err)
		}
		tp.drain()
		if err := in.Click(ctx, p, desktop.ButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		if err := tp.waitDown(p, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		if st := ctl.Status().State; st != core.StateWaiting {
			t.Fatalf("state %v after a click through the capsule, want waiting", st)
		}
		checkForeground(t, "click through the capsule")
	}))

	must(t.Run("annotation pixels pass clicks through and clear during the turn", func(t *testing.T) {
		ov.Annotate(core.Annotation{Kind: core.AnnRect, Rect: annot})
		sbWaitFor(ctx, t, "a visible annotation surface", func() bool {
			s = sbTakeSnap(ctx, t, h)
			return s.otherVisible() != 0
		})
		p := desktop.Point{X: annot.X, Y: annot.Y + annot.H/2} // the rectangle's left stroke
		if err := sbWindowCovers(s.otherVisible(), p); err != nil {
			t.Fatalf("the annotation window: %v", err)
		}
		tp.drain()
		if err := in.Click(ctx, p, desktop.ButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		if err := tp.waitDown(p, 5*time.Second); err != nil {
			t.Fatal(err)
		}
		checkForeground(t, "click through an annotation")
		// Still waiting: what hides the annotation is the clear, not the end of the turn.
		ov.ClearAnnotations("")
		sbWaitFor(ctx, t, "every drawing surface hidden", func() bool {
			s = sbTakeSnap(ctx, t, h)
			return s.otherVisible() == 0
		})
		if st := ctl.Status().State; st != core.StateWaiting {
			t.Fatalf("state %v after ClearAnnotations, want waiting", st)
		}
	}))

	must(t.Run("Allow inside PassThrough reaches the target and answers nothing", func(t *testing.T) {
		before := sbTakeSnap(ctx, t, h)
		btn, ok := before.allow()
		if !ok || btn.t.ApprovalID != first.t.ApprovalID || before.center(btn) != allowAt {
			t.Fatalf("the question changed before PassThrough: %+v at %v, want approval %q at %v", btn.t, before.center(btn), first.t.ApprovalID, allowAt)
		}
		if err := sbButtonAt(btn, allowAt); err != nil {
			t.Fatalf("before PassThrough: %v", err)
		}
		tp.drain()
		sbDrainEvents(events)
		// The callback never fails the test itself: it returns, so the guard restores.
		err := ov.PassThrough(ctx, func() error {
			during, err := sbSnapErr(ctx, h)
			if err != nil {
				return err
			}
			if during.inputAllowed {
				return errors.New("the HUD accepts input inside PassThrough")
			}
			if err := in.Click(ctx, allowAt, desktop.ButtonLeft, 1); err != nil {
				return err
			}
			return tp.waitDown(allowAt, 5*time.Second)
		})
		if err != nil {
			t.Fatalf("PassThrough: %v", err)
		}
		after := sbTakeSnap(ctx, t, h)
		if !after.inputAllowed || after.inputGen == before.inputGen {
			t.Fatalf("after PassThrough: input allowed %v, generation %d -> %d", after.inputAllowed, before.inputGen, after.inputGen)
		}
		time.Sleep(500 * time.Millisecond) // a stray answer would have reached the controller by now
		for {
			select {
			case e, ok := <-events:
				if !ok {
					t.Fatal("the event stream ended")
				}
				if e.Kind == core.EvApprovalResolved {
					t.Fatalf("the approval was answered by a pass-through click: %+v", e.Approval)
				}
				continue
			default:
			}
			break
		}
		if st := ctl.Status().State; st != core.StateWaiting {
			t.Fatalf("state %v after a pass-through click on Allow, want waiting", st)
		}
		checkForeground(t, "pass-through click on Allow")
	}))

	must(t.Run("a deliberate click on Allow allows without taking focus", func(t *testing.T) {
		s = sbTakeSnap(ctx, t, h)
		btn, ok := s.allow()
		if !ok || btn.t.ApprovalID != first.t.ApprovalID {
			t.Fatalf("the Allow button changed: %+v, want approval %q", btn.t, first.t.ApprovalID)
		}
		for _, b := range s.buttons {
			handles = append(handles, b.hwnd)
		}
		if err := sbButtonAt(btn, s.center(btn)); err != nil {
			t.Fatalf("before the click: %v", err)
		}
		tp.drain()
		sbDrainEvents(events)
		if err := in.Click(ctx, s.center(btn), desktop.ButtonLeft, 1); err != nil {
			t.Fatal(err)
		}
		sbWaitEvent(ctx, t, events, "the approval allowed", func(e core.Event) bool {
			return e.Kind == core.EvApprovalResolved && e.Approval != nil && e.Approval.ID == btn.t.ApprovalID &&
				e.Approval.Allowed != nil && *e.Approval.Allowed
		})
		tp.noDown(t, 300*time.Millisecond)
		checkForeground(t, "click on Allow")
		sbWaitFor(ctx, t, "the turn to finish", func() bool { return ctl.Status().State == core.StateDone })
	}))

	must(t.Run("captures contain no fazai surface", func(t *testing.T) {
		// A second question holds still while the capture runs.
		ctl.Submit("star fazai again")
		var prev sbSnap
		sbWaitFor(ctx, t, "a second, settled approval", func() bool {
			cur := sbTakeSnap(ctx, t, h)
			b, ok := cur.allow()
			settled := ok && cur.shown && b.t.ApprovalID != first.t.ApprovalID &&
				ctl.Status().State == core.StateWaiting && cur.samePlace(prev)
			prev = cur
			return settled
		})
		ov.Annotate(core.Annotation{Kind: core.AnnRect, Rect: annot})
		sbWaitFor(ctx, t, "the annotation on screen", func() bool {
			s = sbTakeSnap(ctx, t, h)
			return s.otherVisible() != 0
		})
		if !s.samePlace(prev) {
			t.Fatal("the capsule moved after it settled")
		}
		handles = append(handles, s.surfaces...)
		annotHwnd := s.otherVisible()
		marks := []sbMark{
			{what: "the capsule's left cap", p: s.capsuleMark(), hwnd: s.passive},
			{what: "the annotation's left stroke", p: desktop.Point{X: annot.X, Y: annot.Y + annot.H/2}, hwnd: annotHwnd},
		}
		for _, b := range s.buttons {
			marks = append(marks, sbMark{what: fmt.Sprintf("button %v", b.t.Action), p: s.center(b), hwnd: b.hwnd})
		}
		// Each mark is on its own visible window, or it would prove nothing.
		for _, m := range marks {
			if !windows.IsWindowVisible(m.hwnd) {
				t.Fatalf("%s: window %x is hidden", m.what, m.hwnd)
			}
			if err := sbWindowCovers(m.hwnd, m.p); err != nil {
				t.Fatalf("%s: %v", m.what, err)
			}
		}
		refs, err := sbClearPoints(s, tp.client, out.Logical, annot)
		if err != nil {
			t.Fatal(err)
		}
		// Display affinity per surface: an excluded one stays on screen yet out of captures; one
		// that is not excluded must be hidden for a capture, and outside a guard its own mark is
		// the positive control.
		excluded := map[windows.HWND]bool{}
		for _, hw := range s.surfaces {
			a, err := sbAffinity(hw)
			if err != nil {
				t.Fatal(err)
			}
			excluded[hw] = a == wdaExcludeFromCapture
		}
		t.Logf("references %v; capture exclusion per surface %v", refs, excluded)

		c, err := scr.Capture(ctx, out.Name)
		if err != nil {
			t.Fatal(err)
		}
		if err := sbCheckCapture(c, refs, marks, excluded, true); err != nil {
			t.Fatalf("outside a guard: %v", err)
		}
		all := map[windows.HWND]bool{}
		for _, m := range marks {
			all[m.hwnd] = true
		}
		err = ov.HideForCapture(ctx, func() error {
			for _, hw := range s.surfaces {
				if !excluded[hw] && windows.IsWindowVisible(hw) {
					return fmt.Errorf("surface %x is not excluded from capture and still visible during HideForCapture", hw)
				}
			}
			c, err := scr.Capture(ctx, out.Name)
			if err != nil {
				return err
			}
			return sbCheckCapture(c, refs, marks, all, false)
		})
		if err != nil {
			t.Fatalf("HideForCapture: %v", err)
		}
		sbWaitFor(ctx, t, "the capsule back after the capture", func() bool { return windows.IsWindowVisible(s.passive) })
		ov.ClearAnnotations("")
	}))
}
