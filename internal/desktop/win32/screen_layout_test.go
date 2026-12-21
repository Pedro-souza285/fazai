package win32

import (
	"context"
	"errors"
	"image"
	"math"
	"testing"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

func TestOutputRect(t *testing.T) {
	for _, c := range []struct {
		l, t, r, b int32
		want       desktop.Rect
	}{
		{0, 0, 1920, 1080, desktop.Rect{X: 0, Y: 0, W: 1920, H: 1080}},
		// left of and above the primary
		{-2560, -300, 0, 1140, desktop.Rect{X: -2560, Y: -300, W: 2560, H: 1440}},
		// rotated portrait
		{1920, 0, 3000, 1920, desktop.Rect{X: 1920, Y: 0, W: 1080, H: 1920}},
	} {
		got, err := outputRect(c.l, c.t, c.r, c.b)
		if err != nil || got != c.want {
			t.Errorf("outputRect(%d,%d,%d,%d) = %+v, %v; want %+v", c.l, c.t, c.r, c.b, got, err, c.want)
		}
	}
	for _, c := range [][4]int32{
		{0, 0, 0, 10},
		// inverted
		{10, 0, 0, 10},
		// would wrap in 32 bits
		{math.MinInt32, 0, math.MaxInt32, 10},
		{0, 0, maxCaptureSide + 1, 10},
	} {
		if r, err := outputRect(c[0], c[1], c[2], c[3]); err == nil {
			t.Errorf("outputRect%v = %+v, want an error", c, r)
		}
	}
}

func mon(h uintptr, x, y float64, primary bool) monitor {
	return monitor{handle: h, primary: primary, out: desktop.Output{Name: string(rune('A' + h)), Logical: desktop.Rect{X: x, Y: y, W: 10, H: 10}}}
}

func TestSortMonitors(t *testing.T) {
	ms := []monitor{mon(1, 0, 0, true), mon(2, -10, 0, false), mon(3, 0, -10, false), mon(4, 10, 0, false)}
	sortMonitors(ms)
	var got []uintptr
	for _, m := range ms {
		got = append(got, m.handle)
	}
	want := []uintptr{2, 3, 1, 4}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
}

func TestMarkFocused(t *testing.T) {
	focused := func(ms []monitor) []uintptr {
		var out []uintptr
		for _, m := range ms {
			if m.out.Focused {
				out = append(out, m.handle)
			}
		}
		return out
	}
	for _, c := range []struct {
		name string
		fg   uintptr
		want []uintptr
	}{
		{"foreground monitor", 3, []uintptr{3}},
		{"no foreground window", 0, []uintptr{1}},
		{"foreground on a monitor that went away", 9, []uintptr{1}},
	} {
		ms := []monitor{mon(1, 0, 0, true), mon(2, 10, 0, false), mon(3, 20, 0, false)}
		ms[1].out.Focused = true // stale state is overwritten
		markFocused(ms, c.fg)
		if got := focused(ms); len(got) != len(c.want) || (len(got) > 0 && got[0] != c.want[0]) {
			t.Errorf("%s: focused %v, want %v", c.name, got, c.want)
		}
	}
	ms := []monitor{mon(1, 0, 0, false), mon(2, 10, 0, false)}
	markFocused(ms, 0)
	if got := focused(ms); len(got) != 0 {
		t.Errorf("no primary and no foreground: focused %v, want none", got)
	}
}

func TestPickOutput(t *testing.T) {
	outs := []desktop.Output{{Name: "A"}, {Name: "B", Focused: true}, {Name: "C"}}
	for name, want := range map[string]string{"": "B", "A": "A", "C": "C"} {
		if o, err := pickOutput(outs, name); err != nil || o.Name != want {
			t.Errorf("pickOutput(%q) = %q, %v; want %q", name, o.Name, err, want)
		}
	}
	if _, err := pickOutput(outs, "gone"); err == nil {
		t.Error("a disconnected output was replaced by another")
	}
	if o, err := pickOutput([]desktop.Output{{Name: "A"}, {Name: "B"}}, ""); err != nil || o.Name != "A" {
		t.Errorf("no focus: %q, %v; want the first", o.Name, err)
	}
	if _, err := pickOutput(nil, ""); err == nil {
		t.Error("no outputs accepted")
	}
}

func TestPixelRect(t *testing.T) {
	x, y, w, h, err := pixelRect(desktop.Rect{X: -1920, Y: -1, W: 1920, H: 1080})
	if err != nil || x != -1920 || y != -1 || w != 1920 || h != 1080 {
		t.Fatalf("pixelRect = %d %d %d %d, %v", x, y, w, h, err)
	}
	for _, r := range []desktop.Rect{
		{W: 0, H: 10}, {W: 10, H: -1}, {X: 0.5, W: 10, H: 10}, {W: 10.5, H: 10},
		{X: math.NaN(), W: 10, H: 10}, {W: math.Inf(1), H: 10},
		{X: math.MaxInt32, W: 10, H: 10}, {X: math.MinInt32 - 1.0, W: 10, H: 10},
		{W: maxCaptureSide + 1, H: 1}, {W: maxCaptureSide, H: maxCaptureSide},
	} {
		if _, _, _, _, err := pixelRect(r); err == nil {
			t.Errorf("pixelRect(%+v) accepted", r)
		}
	}
}

// gdiRecorder is a GDI blit that records its calls.
// size is the returned image size; zero means the requested size.
type gdiRecorder struct {
	calls      int
	err        error
	size       image.Point
	x, y       int32
	gotW, gotH int32
}

func (g *gdiRecorder) blit(x, y, w, h int32) (*image.RGBA, error) {
	g.calls++
	g.x, g.y, g.gotW, g.gotH = x, y, w, h
	if g.err != nil {
		return nil, g.err
	}
	sz := g.size
	if sz == (image.Point{}) {
		sz = image.Pt(int(w), int(h))
	}
	return image.NewRGBA(image.Rectangle{Max: sz}), nil
}

var testOutput = desktop.Output{Name: "A", Logical: desktop.Rect{X: -40, Y: 8, W: 4, H: 3}}

func TestCaptureOutputPrefersDuplication(t *testing.T) {
	o := &fakeOpener{}
	c, _ := newTestCapturer(o)
	g := &gdiRecorder{}
	img, err := captureOutput(context.Background(), testOutput, false, c, g.blit)
	if err != nil || img.Bounds().Dx() != 4 || g.calls != 0 || len(o.opened) != 1 {
		t.Fatalf("img %v err %v gdi calls %d opened %d", img, err, g.calls, len(o.opened))
	}
}

func TestCaptureOutputFallsBackToGDI(t *testing.T) {
	o := &fakeOpener{openErr: []error{errors.New("remote session")}}
	c, _ := newTestCapturer(o)
	g := &gdiRecorder{}
	img, err := captureOutput(context.Background(), testOutput, false, c, g.blit)
	if err != nil || img == nil || g.calls != 1 {
		t.Fatalf("img %v err %v gdi calls %d", img, err, g.calls)
	}
	if g.x != -40 || g.y != 8 || g.gotW != 4 || g.gotH != 3 {
		t.Fatalf("GDI blit at %d,%d %dx%d, want the output's physical rectangle", g.x, g.y, g.gotW, g.gotH)
	}
	// While backing off, GDI is used without another attempt.
	if _, err := captureOutput(context.Background(), testOutput, false, c, g.blit); err != nil || g.calls != 2 || len(o.opened) != 0 {
		t.Fatalf("second capture: err %v gdi %d opened %d", err, g.calls, len(o.opened))
	}
}

func TestCaptureOutputGDIOnly(t *testing.T) {
	o := &fakeOpener{}
	c, _ := newTestCapturer(o)
	g := &gdiRecorder{}
	if _, err := captureOutput(context.Background(), testOutput, true, c, g.blit); err != nil || g.calls != 1 || len(o.opened) != 0 {
		t.Fatalf("err %v gdi %d opened %d", err, g.calls, len(o.opened))
	}
}

func TestCaptureOutputErrors(t *testing.T) {
	c, _ := newTestCapturer(&fakeOpener{openErr: []error{errors.New("x")}})
	boom := errors.New("locked session")
	if _, err := captureOutput(context.Background(), testOutput, false, c, (&gdiRecorder{err: boom}).blit); !errors.Is(err, boom) {
		t.Errorf("GDI failure: %v", err)
	}
	if _, err := captureOutput(context.Background(), testOutput, true, c, (&gdiRecorder{size: image.Pt(2, 2)}).blit); err == nil {
		t.Error("a GDI image of the wrong size was returned")
	}
	bad := testOutput
	bad.Logical.W = 0.5
	g := &gdiRecorder{}
	if _, err := captureOutput(context.Background(), bad, false, c, g.blit); err == nil || g.calls != 0 {
		t.Errorf("a fractional output was captured: %v, gdi %d", err, g.calls)
	}
}

func TestCaptureOutputCanceledBeforeFallback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	o := &fakeOpener{openErr: []error{errors.New("x")}}
	c := &dxgiCapturer{open: func(name string) (duplicator, error) {
		cancel() // the caller gives up while duplication is being tried
		return o.open(name)
	}}
	g := &gdiRecorder{}
	if _, err := captureOutput(ctx, testOutput, false, c, g.blit); !errors.Is(err, context.Canceled) || g.calls != 0 {
		t.Fatalf("err %v gdi calls %d; want the context error and no blit", err, g.calls)
	}
}

// Regression: a caller that already gave up must not get a capture, GDI-only included.
func TestCaptureOutputCanceledAtEntry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, gdiOnly := range []bool{false, true} {
		o := &fakeOpener{}
		c, _ := newTestCapturer(o)
		g := &gdiRecorder{}
		if _, err := captureOutput(ctx, testOutput, gdiOnly, c, g.blit); !errors.Is(err, context.Canceled) || g.calls != 0 || len(o.opened) != 0 {
			t.Errorf("gdiOnly=%v: err %v gdi %d opened %d; want the context error and no capture", gdiOnly, err, g.calls, len(o.opened))
		}
	}
}

func TestMonitorCollector(t *testing.T) {
	var c monitorCollector
	for i := range maxMonitors {
		if !c.add(uintptr(i + 1)) {
			t.Fatalf("monitor %d refused", i+1)
		}
	}
	hs, err := c.result()
	if err != nil || len(hs) != maxMonitors || hs[0] != 1 || hs[maxMonitors-1] != maxMonitors {
		t.Fatalf("result = %d handles, %v", len(hs), err)
	}
	hs[0] = 99
	if c.handles[0] != 1 {
		t.Fatal("result shares the collector's memory")
	}
	// One more stops the enumeration and fails it instead of cutting the list short.
	if c.add(maxMonitors + 1) {
		t.Fatal("monitor over the limit accepted")
	}
	if hs, err := c.result(); err == nil {
		t.Fatalf("an over-long desktop listed %d monitors without an error", len(hs))
	}
}
