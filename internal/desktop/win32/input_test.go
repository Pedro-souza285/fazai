package win32

import (
	"context"
	"errors"
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func testInput(f *fakeInput) *Input {
	e := newInput(f)
	e.StepDelay = time.Nanosecond
	return e
}

func holdsNothing(t *testing.T, e *Input) {
	t.Helper()
	if len(e.held) != 0 || len(e.buttons) != 0 {
		t.Errorf("still held: keys %v buttons %v", e.held, e.buttons)
	}
}

func flagsOf(evs []inputEvent) []uint32 {
	out := make([]uint32, len(evs))
	for i, ev := range evs {
		out[i] = ev.flags
	}
	return out
}

func equalFlags(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestClickLandsOnPixelInOneBatch(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	if err := e.Click(context.Background(), desktop.Point{X: 100.7, Y: 200.2}, desktop.ButtonLeft, 2); err != nil {
		t.Fatal(err)
	}
	if f.cx != 100 || f.cy != 200 {
		t.Errorf("cursor at (%d, %d), want (100, 200)", f.cx, f.cy)
	}
	last := f.batches[len(f.batches)-1]
	want := []uint32{mouseeventfLeftDown, mouseeventfLeftUp, mouseeventfLeftDown, mouseeventfLeftUp}
	if got := flagsOf(last); !equalFlags(got, want) {
		t.Errorf("click batch %#x, want %#x", got, want)
	}
	if f.setCalls != 0 {
		t.Errorf("SetCursorPos used %d times; the absolute move should land exactly", f.setCalls)
	}
	holdsNothing(t, e)
}

func TestClickRejectsBadCountAndButton(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	p := desktop.Point{X: 5, Y: 5}
	for _, n := range []int{0, 4, -1} {
		if err := e.Click(context.Background(), p, desktop.ButtonLeft, n); err == nil {
			t.Errorf("count %d accepted", n)
		}
	}
	if err := e.Click(context.Background(), p, desktop.Button(7), 1); err == nil {
		t.Error("unknown button accepted")
	}
	if len(f.batches) != 0 {
		t.Errorf("sent %v", f.batches)
	}
}

func TestOffscreenAndGapsRejected(t *testing.T) {
	f := newFakeInput()
	// A 1920x1080 monitor and a shorter one to its right: below the second is a gap.
	f.rects = []desktop.Rect{{X: 0, Y: 0, W: 1920, H: 1080}, {X: 1920, Y: 0, W: 1280, H: 720}}
	f.vw = 3200
	e := testInput(f)
	ctx := context.Background()
	for _, p := range []desktop.Point{
		{X: 2000, Y: 900}, {X: -1, Y: 5}, {X: 1920, Y: 1080}, {X: 3200, Y: 0},
		{X: math.NaN(), Y: 0}, {X: math.Inf(1), Y: 0}, {X: 1e300, Y: 1e300},
	} {
		if err := e.Move(ctx, p); !errors.Is(err, desktop.ErrOffscreen) {
			t.Errorf("Move(%v) = %v, want ErrOffscreen", p, err)
		}
		if err := e.Drag(ctx, desktop.Point{X: 5, Y: 5}, p); !errors.Is(err, desktop.ErrOffscreen) {
			t.Errorf("Drag to %v = %v, want ErrOffscreen", p, err)
		}
	}
	if len(f.batches) != 0 {
		t.Errorf("offscreen input sent %d batches", len(f.batches))
	}
	if err := e.Move(ctx, desktop.Point{X: 3199.9, Y: 719.9}); err != nil {
		t.Errorf("last pixel of the second monitor: %v", err)
	}
}

func TestNegativeOriginEdges(t *testing.T) {
	f := newFakeInput()
	f.rects = []desktop.Rect{{X: -1920, Y: -200, W: 1920, H: 1080}, {X: 0, Y: 0, W: 2560, H: 1440}}
	f.vx, f.vy, f.vw, f.vh = -1920, -200, 4480, 1640
	e := testInput(f)
	for _, p := range [][2]int32{{-1920, -200}, {-1, 879}, {0, 0}, {2559, 1439}, {-960, 300}} {
		if err := e.Move(context.Background(), desktop.Point{X: float64(p[0]), Y: float64(p[1])}); err != nil {
			t.Fatalf("Move(%v): %v", p, err)
		}
		if f.cx != p[0] || f.cy != p[1] {
			t.Errorf("Move(%v) put the cursor at (%d, %d)", p, f.cx, f.cy)
		}
	}
	if f.setCalls != 0 {
		t.Errorf("SetCursorPos used %d times", f.setCalls)
	}
}

func TestCursorCorrectedWhenWindowsRounds(t *testing.T) {
	f := newFakeInput()
	f.offByOne = true
	e := testInput(f)
	if err := e.Move(context.Background(), desktop.Point{X: 50, Y: 60}); err != nil {
		t.Fatal(err)
	}
	if f.setCalls != 1 || f.cx != 50 || f.cy != 60 {
		t.Errorf("setCalls %d cursor (%d, %d)", f.setCalls, f.cx, f.cy)
	}
}

func TestGlideSendsSeveralSteps(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	if err := e.Move(context.Background(), desktop.Point{X: 1500, Y: 900}); err != nil {
		t.Fatal(err)
	}
	if len(f.batches) < 5 {
		t.Errorf("glide of %d steps, want at least 5", len(f.batches))
	}
	for _, b := range f.batches {
		if len(b) != 1 || b[0].flags != mouseeventfMove|mouseeventfAbsolute|mouseeventfVirtualDesk {
			t.Fatalf("glide batch %+v", b)
		}
	}
}

func TestPartialChordIsReleased(t *testing.T) {
	f := newFakeInput()
	f.limit = 2 // Windows inserts ctrl and shift down, then stops
	e := testInput(f)
	if err := e.Keys(context.Background(), []string{"ctrl", "shift", "a"}); err == nil {
		t.Fatal("partial chord reported success")
	}
	all := f.all()
	if len(all) != 4 {
		t.Fatalf("events %+v, want 2 downs and 2 ups", all)
	}
	ups := map[uint16]bool{}
	for _, ev := range all[2:] {
		if ev.flags&keyeventfKeyUp == 0 {
			t.Errorf("release batch has a press: %+v", ev)
		}
		ups[ev.vk] = true
	}
	if !ups[vkLControl] || !ups[vkLShift] {
		t.Errorf("released %v, want ctrl and shift", ups)
	}
	holdsNothing(t, e)
}

func TestRefusedReleaseStaysTrackedAndBlocksNextAction(t *testing.T) {
	f := newFakeInput()
	f.limit = 1
	f.onSend = func(evs []inputEvent) {
		if evs[0].flags&keyeventfKeyUp != 0 {
			f.blockAll = true // Windows refuses the release
		}
	}
	e := testInput(f)
	if err := e.Keys(context.Background(), []string{"ctrl", "c"}); err == nil {
		t.Fatal("want an error")
	}
	if !e.held[keyID{vk: vkLControl}] {
		t.Fatalf("held %v, want ctrl tracked", e.held)
	}
	f.onSend = nil
	n := len(f.batches)
	if err := e.Type(context.Background(), "x"); err == nil {
		t.Fatal("typing with a stuck ctrl succeeded")
	}
	for _, b := range f.batches[n:] {
		for _, ev := range b {
			if ev.flags&keyeventfUnicode != 0 {
				t.Fatalf("typed with ctrl stuck: %+v", ev)
			}
		}
	}
	f.blockAll = false
	if err := e.ReleaseAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	holdsNothing(t, e)
}

func TestReleaseAllRunsAfterCancel(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	e.held[keyID{vk: vkLShift}] = true
	e.buttons[mouseeventfLeftDown] = true
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.ReleaseAll(ctx); err != nil {
		t.Fatal(err)
	}
	holdsNothing(t, e)
	if got := len(f.all()); got != 2 {
		t.Errorf("released %d events, want 2", got)
	}
}

func TestTypeUnicodeAndNewlines(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	if err := e.Type(context.Background(), "a😀\r\nb\tç\r"); err != nil {
		t.Fatal(err)
	}
	type k struct {
		vk, scan uint16
		up       bool
	}
	var got []k
	for _, ev := range f.all() {
		got = append(got, k{ev.vk, ev.scan, ev.flags&keyeventfKeyUp != 0})
	}
	want := []k{
		{0, 'a', false}, {0, 'a', true},
		{0, 0xD83D, false}, {0, 0xD83D, true}, {0, 0xDE00, false}, {0, 0xDE00, true},
		{vkReturn, 0, false}, {vkReturn, 0, true},
		{0, 'b', false}, {0, 'b', true},
		{vkTab, 0, false}, {vkTab, 0, true},
		{0, 'ç', false}, {0, 'ç', true},
		{vkReturn, 0, false}, {vkReturn, 0, true},
	}
	if len(got) != len(want) {
		t.Fatalf("events %+v\nwant %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	for _, ev := range f.all() {
		if ev.vk == 0 && ev.flags&keyeventfUnicode == 0 {
			t.Errorf("character without KEYEVENTF_UNICODE: %+v", ev)
		}
	}
	holdsNothing(t, e)
}

func TestTypeRejectsWhatItCannotEnter(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	for _, s := range []string{"a\x00b", "back\bspace", "\x1b[31m", "\xff\xfe", "ok\u0085"} {
		if err := e.Type(context.Background(), s); err == nil {
			t.Errorf("Type(%q) accepted", s)
		}
	}
	if len(f.batches) != 0 {
		t.Errorf("sent %v", f.batches)
	}
	// Joiners and non-breaking spaces are text, not control characters.
	if err := e.Type(context.Background(), "👩\u200d💻\u00a0x"); err != nil {
		t.Errorf("emoji sequence: %v", err)
	}
}

func TestTypeStopsOnCancel(t *testing.T) {
	f := newFakeInput()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onSend = func([]inputEvent) { cancel() }
	e := testInput(f)
	if err := e.Type(ctx, "hello"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
	if n := len(f.batches); n != 1 {
		t.Errorf("%d batches after cancel, want 1", n)
	}
	holdsNothing(t, e)
}

func TestDragCancelledMidGlideReleasesButton(t *testing.T) {
	f := newFakeInput()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pressed := false
	f.onSend = func(evs []inputEvent) {
		if evs[0].flags&mouseeventfLeftDown != 0 {
			pressed = true
		} else if pressed && evs[0].flags&mouseeventfMove != 0 {
			cancel()
		}
	}
	e := testInput(f)
	err := e.Drag(ctx, desktop.Point{X: 10, Y: 10}, desktop.Point{X: 900, Y: 700})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
	p := f.pressed()
	if len(p) != 2 || p[0].flags != mouseeventfLeftDown || p[1].flags != mouseeventfLeftUp {
		t.Errorf("buttons %#x, want down then up", flagsOf(p))
	}
	holdsNothing(t, e)
}

func TestDragPressesMovesReleases(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	if err := e.Drag(context.Background(), desktop.Point{X: 10, Y: 10}, desktop.Point{X: 400, Y: 300}); err != nil {
		t.Fatal(err)
	}
	if f.cx != 400 || f.cy != 300 {
		t.Errorf("released at (%d, %d)", f.cx, f.cy)
	}
	p := f.pressed()
	if len(p) != 2 || p[0].flags != mouseeventfLeftDown || p[1].flags != mouseeventfLeftUp {
		t.Errorf("buttons %#x", flagsOf(p))
	}
}

func TestScrollDirections(t *testing.T) {
	f := newFakeInput()
	e := testInput(f)
	if err := e.Scroll(context.Background(), desktop.Point{X: 5, Y: 5}, -1, 2); err != nil {
		t.Fatal(err)
	}
	last := f.batches[len(f.batches)-1]
	if len(last) != 2 || last[0].flags != mouseeventfWheel || last[0].mouseData != -240 ||
		last[1].flags != mouseeventfHWheel || last[1].mouseData != -120 {
		t.Errorf("wheel batch %+v", last)
	}
	for _, s := range []int{math.MaxInt32/wheelDelta + 1, math.MinInt32/wheelDelta - 1} {
		if err := e.Scroll(context.Background(), desktop.Point{X: 5, Y: 5}, 0, s); err == nil {
			t.Errorf("scroll %d accepted", s)
		}
	}
}

func TestSwappedButtonsSendPhysicalButton(t *testing.T) {
	f := newFakeInput()
	f.swapped = true
	e := testInput(f)
	if err := e.Click(context.Background(), desktop.Point{X: 5, Y: 5}, desktop.ButtonLeft, 1); err != nil {
		t.Fatal(err)
	}
	if got := flagsOf(f.pressed()); !equalFlags(got, []uint32{mouseeventfRightDown, mouseeventfRightUp}) {
		t.Errorf("left click with swapped buttons sent %#x", got)
	}
}

func TestKeysChordAndLayoutPunctuation(t *testing.T) {
	f := newFakeInput()
	f.layout['/'] = layoutKey{vk: 0x37, shift: true} // German: Shift+7
	e := testInput(f)
	if err := e.Keys(context.Background(), []string{"ctrl", "/"}); err != nil {
		t.Fatal(err)
	}
	var seq []uint16
	for _, ev := range f.all() {
		v := ev.vk
		if ev.flags&keyeventfKeyUp != 0 {
			v |= 0x8000
		}
		seq = append(seq, v)
	}
	want := []uint16{vkLControl, vkLShift, 0x37, 0x8000 | 0x37, 0x8000 | vkLShift, 0x8000 | vkLControl}
	if len(seq) != len(want) {
		t.Fatalf("chord %#x, want %#x", seq, want)
	}
	for i := range want {
		if seq[i] != want[i] {
			t.Fatalf("chord %#x, want %#x", seq, want)
		}
	}
	if err := e.Keys(context.Background(), []string{"ctrl", ";"}); err == nil {
		t.Error("a character missing from the layout was accepted")
	}
	if err := e.Keys(context.Background(), []string{"hyper"}); err == nil {
		t.Error("unknown key accepted")
	}
	if err := e.Keys(context.Background(), nil); err == nil {
		t.Error("empty chord accepted")
	}
}

func TestKeysExtendedFlagAndScanCode(t *testing.T) {
	f := newFakeInput()
	f.scans[vkLeft] = 0x4B
	e := testInput(f)
	if err := e.Keys(context.Background(), []string{"left"}); err != nil {
		t.Fatal(err)
	}
	for _, ev := range f.all() {
		if ev.flags&keyeventfExtendedKey == 0 || ev.scan != 0x4B {
			t.Errorf("left arrow event %+v, want extended with scan 0x4b", ev)
		}
	}
}

func TestNormalizeLandsOnEveryPixel(t *testing.T) {
	for _, c := range []struct{ origin, size int32 }{{0, 1920}, {-1920, 3840}, {-3000, 7680}, {0, 1366}, {5, 3}} {
		for v := c.origin; v < c.origin+c.size; v++ {
			n := normalize(v, c.origin, c.size)
			if n < 0 || n > 65535 {
				t.Fatalf("normalize(%d, %d, %d) = %d out of range", v, c.origin, c.size, n)
			}
			// Windows: pixel = origin + n*size/65536, truncated.
			if got := c.origin + int32(int64(n)*int64(c.size)/65536); got != v {
				t.Fatalf("normalize(%d, %d, %d) = %d lands on %d", v, c.origin, c.size, n, got)
			}
		}
	}
	if n := normalize(7, 0, 1); n != 0 {
		t.Errorf("one-pixel screen: %d", n)
	}
}

// Regressions found in review: each failed before its fix.

func TestRegressionCancelDuringCursorConfirmDoesNotWarp(t *testing.T) {
	f := newFakeInput()
	f.offByOne = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onCur = func(n int) {
		if n == 2 { // the read that confirms the glide
			cancel()
		}
	}
	e := testInput(f)
	if err := e.Move(ctx, desktop.Point{X: 300, Y: 300}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want canceled", err)
	}
	if f.setCalls != 0 {
		t.Errorf("SetCursorPos ran %d times after cancel", f.setCalls)
	}
}

func TestRegressionDragCancelledBeforePressSendsNoButton(t *testing.T) {
	f := newFakeInput()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onCur = func(n int) {
		if n == 2 { // confirming the pointer at from
			cancel()
		}
	}
	e := testInput(f)
	if err := e.Drag(ctx, desktop.Point{X: 10, Y: 10}, desktop.Point{X: 400, Y: 300}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want canceled", err)
	}
	if p := f.pressed(); len(p) != 0 {
		t.Errorf("buttons sent after cancel: %#x", flagsOf(p))
	}
}

func TestRegressionKeysCancelledDuringLookupSendsNothing(t *testing.T) {
	f := newFakeInput()
	f.layout['/'] = layoutKey{vk: 0xBF}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onLay = cancel
	e := testInput(f)
	if err := e.Keys(ctx, []string{"ctrl", "/"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err %v, want canceled", err)
	}
	if len(f.batches) != 0 {
		t.Errorf("keys sent after cancel: %+v", f.batches)
	}
}

func TestRegressionScrollOverflowRejectedBeforeMultiply(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("needs a 64-bit int")
	}
	// 153722867280912931 * 120 wraps to 104 in 64 bits.
	var huge int64 = 153722867280912931
	f := newFakeInput()
	e := testInput(f)
	if err := e.Scroll(context.Background(), desktop.Point{X: 5, Y: 5}, 0, int(huge)); err == nil {
		t.Error("wrapping scroll accepted")
	}
	if err := e.Scroll(context.Background(), desktop.Point{X: 5, Y: 5}, int(huge), 0); err == nil {
		t.Error("wrapping horizontal scroll accepted")
	}
	if len(f.batches) != 0 {
		t.Errorf("sent %+v", f.batches)
	}
}

func TestRegressionDragReleasesPressedButtonAfterSwapChange(t *testing.T) {
	f := newFakeInput()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pressed := false
	f.onSend = func(evs []inputEvent) {
		if evs[0].flags&mouseeventfLeftDown != 0 {
			pressed = true
		} else if pressed && evs[0].flags&mouseeventfMove != 0 {
			// The down is recorded; the user flips the setting during the glide and the action
			// is cancelled, so the release comes from the held state.
			f.swapped = true
			cancel()
		}
	}
	e := testInput(f)
	err := e.Drag(ctx, desktop.Point{X: 10, Y: 10}, desktop.Point{X: 500, Y: 400})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want canceled", err)
	}
	if got := flagsOf(f.pressed()); !equalFlags(got, []uint32{mouseeventfLeftDown, mouseeventfLeftUp}) {
		t.Errorf("buttons %#x, want left down then left up", got)
	}
	holdsNothing(t, e)
}

func TestRegressionReleaseUsesPressedButtonAfterSwapChange(t *testing.T) {
	f := newFakeInput()
	f.limit = 1 // the click's up is not inserted
	f.onSend = func(evs []inputEvent) {
		if len(evs) == 1 && evs[0].flags&(mouseeventfLeftUp|mouseeventfRightUp) != 0 {
			f.blockAll = true // and Windows refuses the lone release too
		}
	}
	e := testInput(f)
	if err := e.Click(context.Background(), desktop.Point{X: 10, Y: 10}, desktop.ButtonLeft, 1); err == nil {
		t.Fatal("partial click reported success")
	}
	if got := flagsOf(f.pressed()); !equalFlags(got, []uint32{mouseeventfLeftDown}) {
		t.Fatalf("buttons inserted by the click %#x, want one left down", got)
	}
	f.onSend, f.blockAll = nil, false
	f.swapped = true // the user flips the setting before the retry
	if err := e.ReleaseAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := flagsOf(f.pressed()); !equalFlags(got, []uint32{mouseeventfLeftDown, mouseeventfLeftUp}) {
		t.Errorf("buttons %#x, want left down then left up", got)
	}
	holdsNothing(t, e)
}

func TestRegressionNormalizeAndGlideDoNotWrap(t *testing.T) {
	if n := normalize(math.MaxInt32, math.MinInt32, math.MaxInt32); n != 65535 {
		t.Errorf("normalize at the far right = %d, want 65535", n)
	}
	if n := normalize(math.MinInt32, math.MaxInt32, 100); n != 0 {
		t.Errorf("normalize left of the origin = %d, want 0", n)
	}
	pts, _ := glidePath(math.MinInt32, 0, math.MaxInt32, 0)
	if mid := pts[len(pts)/2][0]; mid <= 0 {
		t.Errorf("glide midpoint x = %d, want past the middle of the span", mid)
	}
}

func TestRegressionPointOutsideVirtualScreenRejected(t *testing.T) {
	f := newFakeInput()
	// The monitor list knows a second monitor the virtual screen no longer covers.
	f.rects = append(f.rects, desktop.Rect{X: 1920, Y: 0, W: 1920, H: 1080})
	e := testInput(f)
	if err := e.Move(context.Background(), desktop.Point{X: 2500, Y: 500}); err == nil {
		t.Error("point outside the virtual screen accepted")
	}
	if len(f.batches) != 0 || f.setCalls != 0 {
		t.Errorf("input sent for a stale layout: %d batches, %d SetCursorPos", len(f.batches), f.setCalls)
	}
}

func TestRegressionInitialCursorFailureSendsNothing(t *testing.T) {
	f := newFakeInput()
	f.cursorErr = errors.New("access denied")
	e := testInput(f)
	if err := e.Click(context.Background(), desktop.Point{X: 50, Y: 50}, desktop.ButtonLeft, 1); err == nil {
		t.Error("click without a readable cursor succeeded")
	}
	if len(f.batches) != 0 {
		t.Errorf("sent %+v", f.batches)
	}
}

func TestRegressionKeyUpReusesDownEvent(t *testing.T) {
	f := newFakeInput()
	next := uint16(0x20)
	f.onScan = func() {
		next++
		f.scans['A'] = next // the layout changes between down and up
	}
	e := testInput(f)
	if err := e.Keys(context.Background(), []string{"a"}); err != nil {
		t.Fatal(err)
	}
	all := f.all()
	if len(all) != 2 || all[0].scan != all[1].scan || all[0].vk != all[1].vk {
		t.Errorf("down %+v and up %+v differ", all[0], all[1])
	}
}
