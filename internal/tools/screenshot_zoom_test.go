package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// refImageTokens is the visual-token estimate fazai's sizing policy uses for a w x h image,
// ceil(w/28)*ceil(h/28), kept here independently of production.
func refImageTokens(w, h int) int { return ((w + 27) / 28) * ((h + 27) / 28) }

// refTokenBudget is fazai's conservative per-image budget: staying under it keeps a screenshot
// small enough that the model should see exactly the pixels fazai maps coordinates from.
const refTokenBudget = 1568

// A full-output screenshot of a 4:3 or 5:4 monitor must fit the token budget as well as the edge
// cap: 1280x960 costs 46x35 = 1610 tokens and 1280x1024 costs 46x37 = 1702.
func TestScreenshotFullOutputStaysInTokenBudget(t *testing.T) {
	for _, o := range []desktop.Output{
		{Name: "VGA-1", Logical: desktop.Rect{W: 2048, H: 1536}, Scale: 1, Focused: true},                     // 4:3
		{Name: "DVI-1", Logical: desktop.Rect{W: 1280, H: 1024}, Scale: 1, Focused: true},                     // 5:4
		{Name: "DP-2", Logical: desktop.Rect{X: -1024, Y: -768, W: 1024, H: 768}, Scale: 1.25, Focused: true}, // 4:3, HiDPI, negative origin
	} {
		d := newDeps(t)
		d.scr.Layout = []desktop.Output{o}
		w, h := decodeImage(t, d.shoot(t, ""))
		if max(w, h) > 1280 {
			t.Errorf("%s: %dx%d is over the 1280 edge cap", o.Name, w, h)
		}
		if c := refImageTokens(w, h); c > refTokenBudget {
			t.Errorf("%s: %dx%d costs %d tokens, over %d", o.Name, w, h, c, refTokenBudget)
		}
	}
}

// patScreen captures every output as an image whose Rect starts at min (a nonzero origin) and
// whose pixel at native (x, y), counted from that origin, is patColor(x, y): a crop at the wrong
// place or with the origin ignored shows up as wrong pixels.
type patScreen struct {
	mu     sync.Mutex
	layout []desktop.Output
	min    image.Point
	size   map[string]image.Point // native size override per output
	hook   func(name string)      // runs inside Capture, once per call
	shots  int
}

func patColor(x, y int) color.RGBA {
	return color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x>>8 | (y>>8)<<4), A: 0xff}
}

func (s *patScreen) Outputs(context.Context) ([]desktop.Output, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]desktop.Output(nil), s.layout...), nil
}

func (s *patScreen) Capture(_ context.Context, name string) (desktop.Capture, error) {
	s.mu.Lock()
	s.shots++
	hook := s.hook
	layout := append([]desktop.Output(nil), s.layout...)
	sz, ok := s.size[name]
	s.mu.Unlock()
	if hook != nil {
		hook(name)
	}
	for _, o := range layout {
		if o.Name != name {
			continue
		}
		if !ok {
			sz = image.Pt(int(o.Logical.W*o.Scale), int(o.Logical.H*o.Scale))
		}
		img := image.NewRGBA(image.Rectangle{Min: s.min, Max: s.min.Add(sz)})
		for y := 0; y < sz.Y; y++ {
			for x := 0; x < sz.X; x++ {
				img.SetRGBA(s.min.X+x, s.min.Y+y, patColor(x, y))
			}
		}
		return desktop.Capture{Output: o, Image: img}, nil
	}
	return desktop.Capture{}, fmt.Errorf("pat: no output %q", name)
}

func (s *patScreen) setHook(h func(string)) {
	s.mu.Lock()
	s.hook = h
	s.mu.Unlock()
}

// patOutputs: P-1 sits up and left of the origin at scale 1.5 (1200x900 native, sent unscaled);
// P-2 is a plain 1000x800 output to its right.
func patOutputs() []desktop.Output {
	return []desktop.Output{
		{Name: "P-1", Logical: desktop.Rect{X: -800, Y: -600, W: 800, H: 600}, Scale: 1.5, Focused: true},
		{Name: "P-2", Logical: desktop.Rect{X: 0, Y: -600, W: 1000, H: 800}, Scale: 1},
	}
}

type patDeps struct {
	reg *Registry
	scr *patScreen
	in  *fake.Input
}

func newPatDeps(t *testing.T) *patDeps {
	t.Helper()
	scr := &patScreen{layout: patOutputs(), min: image.Pt(7, 5)}
	in := &fake.Input{Layout: patOutputs()}
	reg, err := New(Dependencies{Screen: scr, Input: in})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	return &patDeps{reg: reg, scr: scr, in: in}
}

func (p *patDeps) run(t *testing.T, name, args string) mcp.CallResult {
	t.Helper()
	pr, err := p.reg.Prepare(context.Background(), name, json.RawMessage(args))
	if err != nil {
		t.Fatalf("Prepare %s %s: %v", name, args, err)
	}
	res, err := pr.Run(context.Background())
	if err != nil {
		t.Fatalf("Run %s %s: %v", name, args, err)
	}
	return res
}

// checkPixels decodes the result's PNG and requires it to be exactly the w x h native pixels of
// the pattern starting at native (x0, y0).
func checkPixels(t *testing.T, res mcp.CallResult, x0, y0, w, h int) {
	t.Helper()
	if gw, gh := decodeImage(t, res); gw != w || gh != h {
		t.Fatalf("image %dx%d, want %dx%d", gw, gh, w, h)
	}
	raw, err := base64.StdEncoding.DecodeString(res.Content[1].Data)
	if err != nil {
		t.Fatal(err)
	}
	m, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b := m.Bounds()
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			got := color.RGBAModel.Convert(m.At(b.Min.X+x, b.Min.Y+y)).(color.RGBA)
			if want := patColor(x0+x, y0+y); got != want {
				t.Fatalf("pixel (%d,%d) = %v, want native (%d,%d) = %v", x, y, got, x0+x, y0+y, want)
			}
		}
	}
}

// wantLastClick requires the last input to be a left click at logical (x, y), within 1e-9.
func wantLastClick(t *testing.T, in *fake.Input, x, y float64) {
	t.Helper()
	l := in.Lines()
	if len(l) == 0 {
		t.Fatal("no input recorded")
	}
	var gx, gy float64
	if _, err := fmt.Sscanf(l[len(l)-1], "click %g,%g left x1", &gx, &gy); err != nil || !near(gx, x) || !near(gy, y) {
		t.Fatalf("last input %q, want a left click at (%g, %g)", l[len(l)-1], x, y)
	}
}

// Full screenshot, an edge zoom and a zoom of that zoom all send exact native pixels from a
// capture with a nonzero origin, and pointer pixels follow the latest image on a negative-origin
// output.
func TestZoomNativePixelsRepeatAndEdges(t *testing.T) {
	p := newPatDeps(t)
	checkPixels(t, p.run(t, "screenshot", `{}`), 0, 0, 1200, 900)

	// The bottom-right corner, touching both far edges.
	res := p.run(t, "screenshot", `{"x":1100,"y":800,"width":100,"height":100}`)
	checkPixels(t, res, 1100, 800, 100, 100)
	if !strings.Contains(res.Content[0].Text, "zoom of output P-1") {
		t.Fatalf("inventory does not describe the zoom:\n%s", res.Content[0].Text)
	}
	p.run(t, "click", `{"x":0,"y":0}`)
	// native (1100,800) at scale 1.5 from (-800,-600)
	wantLastClick(t, p.in, -800+1100/1.5, -600+800/1.5)

	// A zoom of the zoom, inside it.
	res = p.run(t, "screenshot", `{"x":10,"y":20,"width":50,"height":40}`)
	checkPixels(t, res, 1110, 820, 50, 40)
	p.run(t, "click", `{"x":0,"y":0}`)
	wantLastClick(t, p.in, -800+1110/1.5, -600+820/1.5)

	// The top-left corner of the whole output after a fresh full screenshot.
	p.run(t, "screenshot", `{}`)
	checkPixels(t, p.run(t, "screenshot", `{"x":0,"y":0,"width":16,"height":16}`), 0, 0, 16, 16)
	p.run(t, "click", `{"x":15,"y":15}`)
	wantLastClick(t, p.in, -800+15/1.5, -600+15/1.5)
	// A pixel past the zoomed image is refused, never clamped onto it.
	if _, err := p.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":16,"y":0}`)); err == nil {
		t.Fatal("a pixel outside the zoomed image must be rejected")
	}
}

// A full screenshot that the token budget shrinks still zooms back to native pixels.
func TestZoomFromBudgetScaledShot(t *testing.T) {
	p := newPatDeps(t)
	p.scr.layout = []desktop.Output{{Name: "P-1", Logical: desktop.Rect{X: -1280, Y: 0, W: 1280, H: 1024}, Scale: 1, Focused: true}}
	p.in.Layout = p.scr.layout
	if w, h := decodeImage(t, p.run(t, "screenshot", `{}`)); w != 1225 || h != 980 {
		t.Fatalf("5:4 image %dx%d, want 1225x980", w, h)
	}
	// Image pixels (0,0)-(1225,980) span the whole 1280x1024 capture.
	checkPixels(t, p.run(t, "screenshot", `{"x":1125,"y":880,"width":100,"height":100}`),
		1125*1280/1225, 880*1024/980, 1280-1125*1280/1225, 1024-880*1024/980)
}

// Fractional image pixels widen to the whole native pixels they touch: floor on the first edge,
// ceil on the last, and the logical view is exactly those native pixels.
func TestZoomFloorCeilCoverage(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "") // eDP-1: 1536x960 logical at 1.25, 1920x1200 native, 1280x800 image
	for _, c := range []struct {
		args string
		w, h int
		text string
	}{
		// 1.5 native pixels per image pixel: [1.5, 31.5) widens to [1, 32).
		{`{"x":1,"y":1,"width":20,"height":20}`, 31, 31, "logical rect (0.8,0.8) 24.8x24.8"},
		// [0.75, 30.75) widens to [0, 31).
		{`{"x":0.5,"y":0.5,"width":20,"height":20}`, 31, 31, "logical rect (0,0) 24.8x24.8"},
		// The far edges exactly: [1890, 1920) x [1170, 1200).
		{`{"x":1260,"y":780,"width":20,"height":20}`, 30, 30, "logical rect (1512,936) 24x24"},
	} {
		d.shoot(t, "")
		res := d.run(t, "screenshot", c.args)
		if w, h := decodeImage(t, res); w != c.w || h != c.h {
			t.Fatalf("%s: image %dx%d, want %dx%d", c.args, w, h, c.w, c.h)
		}
		if !strings.Contains(res.Content[0].Text, c.text) {
			t.Fatalf("%s: inventory lacks %q:\n%s", c.args, c.text, res.Content[0].Text)
		}
	}
}

func TestZoomPrepareRejections(t *testing.T) {
	prep := func(d *deps, args string) error {
		_, err := d.reg.Prepare(context.Background(), "screenshot", json.RawMessage(args))
		return err
	}
	d := newDeps(t)
	if err := prep(d, `{"x":0,"y":0,"width":100,"height":100}`); err == nil || !strings.Contains(err.Error(), "screenshot first") {
		t.Fatalf("zoom with no screenshot: %v", err)
	}
	d.shoot(t, "")
	for _, args := range []string{
		`{"x":0}`,
		`{"x":0,"y":0}`,
		`{"x":0,"y":0,"width":100}`,
		`{"y":0,"width":100,"height":100}`,
		`{"width":100,"height":100}`,
	} {
		if err := prep(d, args); err == nil || !strings.Contains(err.Error(), "all of x, y, width and height") {
			t.Errorf("%s: err %v, want the all-or-none error", args, err)
		}
	}
	for _, args := range []string{
		`{"x":1200,"y":0,"width":100,"height":100}`,              // past the right edge
		`{"x":0,"y":700,"width":100,"height":101}`,               // past the bottom edge
		`{"x":-1,"y":0,"width":100,"height":100}`,                // negative origin
		`{"x":0,"y":-0.5,"width":100,"height":100}`,              // negative origin
		`{"x":1280,"y":0,"width":1,"height":1}`,                  // origin on the far edge
		`{"x":0,"y":0,"width":0,"height":100}`,                   // empty
		`{"x":0,"y":0,"width":100,"height":-5}`,                  // negative size
		`{"x":0,"y":0,"width":1e308,"height":1e308}`,             // huge
		`{"x":1e308,"y":0,"width":10,"height":10}`,               // huge origin
		`{"x":-1e308,"y":0,"width":1e308,"height":10}`,           // cancels to an in-range edge
		`{"x":10,"y":10,"width":5,"height":5}`,                   // 8x8 native pixels: too small
		`{"x":10,"y":10,"width":10,"height":100}`,                // 15 native pixels wide
		`{"x":0,"y":0,"width":100,"height":100,"output":"DP-7"}`, // DP-7 never captured
		`{"x":0,"y":0,"width":100,"height":100,"output":"HDMI-9"}`,
		`{"x":"0","y":0,"width":100,"height":100}`, // wrong type
	} {
		if err := prep(d, args); err == nil {
			t.Errorf("%s: want error", args)
		}
	}
	if d.scr.Shots != 1 {
		t.Fatalf("rejected zooms captured: %d shots, want 1", d.scr.Shots)
	}
	// The rejections left the full screenshot in place.
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "click 768,480 left x1" {
		t.Fatalf("input %v", got)
	}
}

// Nonfinite sizes never reach the zoom: groundRect refuses them before any mapping.
func TestZoomNonfiniteBoxes(t *testing.T) {
	s := shot{
		rect: desktop.Rect{W: 1536, H: 960}, out: desktop.Rect{W: 1536, H: 960}, scale: 1.25,
		nat: image.Rect(0, 0, 1920, 1200), nw: 1920, nh: 1200, w: 1280, h: 800, rev: 1,
	}
	nan, inf := math.NaN(), math.Inf(1)
	for _, b := range [][4]float64{
		{nan, 0, 10, 10}, {0, nan, 10, 10}, {0, 0, nan, 10}, {0, 0, 10, nan},
		{inf, 0, 10, 10}, {0, 0, inf, 10}, {0, 0, 10, -inf}, {0, 0, math.MaxFloat64, 10},
	} {
		if _, err := groundRect("screenshot", s, "eDP-1", b[0], b[1], b[2], b[3]); err == nil {
			t.Errorf("groundRect%v accepted", b)
		}
		if _, err := zoomNative(s, b[0], b[1], b[2], b[3]); err == nil {
			t.Errorf("zoomNative%v accepted", b)
		}
	}
	// A shot without pixels has nothing to zoom into.
	if _, err := zoomNative(shot{}, 0, 0, 1, 1); err == nil {
		t.Error("zoomNative on an empty shot accepted")
	}
}

// A zoom prepared on a shot that is no longer current, or a reset, captures nothing.
func TestZoomRunRejectsStaleState(t *testing.T) {
	zoom := `{"x":640,"y":400,"width":320,"height":200}`
	for _, c := range []struct {
		name   string
		change func(d *deps)
		want   string
	}{
		{"reset", func(d *deps) { d.reg.Reset() }, "reset"},
		{"newer screenshot", func(d *deps) { d.shoot(t, "") }, "newer screenshot"},
		{"newer zoom", func(d *deps) { d.run(t, "screenshot", `{"x":0,"y":0,"width":100,"height":100}`) }, "newer screenshot"},
	} {
		d := newDeps(t)
		d.shoot(t, "")
		p := d.prepare(t, "screenshot", zoom)
		c.change(d)
		shots := d.scr.Shots
		if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err %v, want %q", c.name, err, c.want)
		}
		if d.scr.Shots != shots {
			t.Fatalf("%s: the stale zoom captured", c.name)
		}
	}
	// A screenshot of another output does not supersede the zoom's base.
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "screenshot", zoom)
	d.shoot(t, "DP-7")
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("zoom after another output's screenshot: %v", err)
	}
	if w, h := decodeImage(t, res); w != 480 || h != 300 {
		t.Fatalf("zoom %dx%d, want 480x300", w, h)
	}
}

// Geometry is checked against the zoom's base shot before any pixel is cut.
func TestZoomRunRejectsGeometryChange(t *testing.T) {
	zoom := `{"x":100,"y":100,"width":200,"height":200}`
	for _, c := range []struct {
		name   string
		change func(p *patDeps)
		want   string
	}{
		{"moved", func(p *patDeps) { p.scr.layout[0].Logical.X = -790 }, "moved"},
		{"rescaled", func(p *patDeps) { p.scr.layout[0].Scale = 2 }, "rescaled"},
		{"native size", func(p *patDeps) { p.scr.size = map[string]image.Point{"P-1": image.Pt(1600, 1200)} }, "captures 1600x1200"},
		{"gone", func(p *patDeps) { p.scr.layout = p.scr.layout[1:] }, "no output"},
	} {
		p := newPatDeps(t)
		p.run(t, "screenshot", `{}`)
		pr, err := p.reg.Prepare(context.Background(), "screenshot", json.RawMessage(zoom))
		if err != nil {
			t.Fatal(err)
		}
		p.scr.mu.Lock()
		c.change(p)
		p.scr.mu.Unlock()
		if _, err := pr.Run(context.Background()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: err %v, want %q", c.name, err, c.want)
		}
		// The full screenshot is still the output's shot: the failed zoom recorded nothing.
		p.reg.mu.Lock()
		s := p.reg.shots["P-1"]
		p.reg.mu.Unlock()
		if s.w != 1200 || s.h != 900 || s.rect != patOutputs()[0].Logical {
			t.Fatalf("%s: shot after a failed zoom = %+v", c.name, s)
		}
	}
}

// A newer screenshot of the same output recorded while the zoom is capturing wins: the zoom is
// not published over it.
func TestZoomSupersededDuringCapture(t *testing.T) {
	p := newPatDeps(t)
	p.run(t, "screenshot", `{}`)
	pr, err := p.reg.Prepare(context.Background(), "screenshot", json.RawMessage(`{"x":100,"y":100,"width":200,"height":200}`))
	if err != nil {
		t.Fatal(err)
	}
	// The hook runs inside the zoom's Capture; the nested screenshot's own Capture skips it.
	fired := false
	p.scr.setHook(func(string) {
		if !fired {
			fired = true
			p.run(t, "screenshot", `{"output":"P-1"}`)
		}
	})
	if _, err := pr.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "newer screenshot") {
		t.Fatalf("superseded zoom: err %v", err)
	}
	p.scr.setHook(nil)
	// The newer full screenshot stands: pixel (600,450) is native (600,450).
	p.run(t, "click", `{"x":600,"y":450}`)
	wantLastClick(t, p.in, -800+600/1.5, -600+450/1.5)
}

// A reset or a cancel while the zoom is capturing publishes nothing.
func TestZoomResetOrCancelDuringCapture(t *testing.T) {
	for _, cancelIt := range []bool{false, true} {
		p := newPatDeps(t)
		p.run(t, "screenshot", `{}`)
		pr, err := p.reg.Prepare(context.Background(), "screenshot", json.RawMessage(`{"x":100,"y":100,"width":200,"height":200}`))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		p.scr.setHook(func(string) {
			if cancelIt {
				cancel()
			} else {
				p.reg.Reset()
			}
		})
		_, err = pr.Run(ctx)
		cancel()
		if err == nil {
			t.Fatalf("cancel=%v: zoom succeeded", cancelIt)
		}
		p.reg.mu.Lock()
		s, ok := p.reg.shots["P-1"]
		p.reg.mu.Unlock()
		if cancelIt && (!ok || s.w != 1200) {
			t.Fatalf("canceled zoom replaced the shot: %+v %v", s, ok)
		}
		if !cancelIt && ok {
			t.Fatalf("zoom recorded a shot after a reset: %+v", s)
		}
	}
}

// After a reset every shot is gone: a zoom needs a new screenshot first.
func TestZoomAfterFullReset(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	d.shoot(t, "DP-7")
	d.reg.Reset()
	for _, args := range []string{
		`{"x":0,"y":0,"width":100,"height":100}`,
		`{"x":0,"y":0,"width":100,"height":100,"output":"eDP-1"}`,
		`{"x":0,"y":0,"width":100,"height":100,"output":"DP-7"}`,
	} {
		if _, err := d.reg.Prepare(context.Background(), "screenshot", json.RawMessage(args)); err == nil {
			t.Errorf("%s after reset: want error", args)
		}
	}
}

func TestZoomHidesOverlayForCapture(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	d.run(t, "screenshot", `{"x":640,"y":400,"width":320,"height":200}`)
	want := []string{"hide", "capture", "show", "hide", "capture", "show"}
	if got := d.r.lines(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

// The zoom follows the last captured output by default and the named output otherwise; each
// output keeps its own latest image for pointer pixels.
func TestZoomPerOutput(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")     // eDP-1
	d.shoot(t, "DP-7") // last; 3440x1440 native → 1280x536 image
	res := d.run(t, "screenshot", `{"x":0,"y":0,"width":100,"height":100}`)
	if !strings.Contains(res.Content[0].Text, "zoom of output DP-7") {
		t.Fatalf("default zoom target:\n%s", res.Content[0].Text)
	}
	// floor(0) to ceil(100*3440/1280 = 268.75) and ceil(100*1440/536 = 268.66)
	if w, h := decodeImage(t, res); w != 269 || h != 269 {
		t.Fatalf("DP-7 zoom %dx%d, want 269x269", w, h)
	}
	res = d.run(t, "screenshot", `{"x":640,"y":400,"width":320,"height":200,"output":"eDP-1"}`)
	if w, h := decodeImage(t, res); w != 480 || h != 300 || !strings.Contains(res.Content[0].Text, "logical rect (768,480) 384x240") {
		t.Fatalf("eDP-1 zoom %dx%d:\n%s", w, h, res.Content[0].Text)
	}
	d.run(t, "click", `{"x":240,"y":150}`)                 // last output: eDP-1's zoom
	d.run(t, "click", `{"x":100,"y":100,"output":"DP-7"}`) // DP-7's zoom at scale 1, origin (1536,-26)
	if got := d.in.Lines(); len(got) != 2 || got[0] != "click 960,600 left x1" || got[1] != "click 1636,74 left x1" {
		t.Fatalf("input %v", got)
	}
	// A full screenshot restores whole-output pixels.
	d.shoot(t, "eDP-1")
	d.run(t, "click", `{"x":640,"y":400}`)
	if got := d.in.Lines(); len(got) != 3 || got[2] != "click 768,480 left x1" {
		t.Fatalf("input %v", got)
	}
}

// A pointer call prepared on the full screenshot cannot run after a zoom replaced it, and a call
// prepared on the zoom checks the whole output's geometry, not the zoomed area.
func TestPreparedCallsAcrossZoom(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	stale := d.prepare(t, "click", `{"x":640,"y":400}`)
	d.run(t, "screenshot", `{"x":640,"y":400,"width":320,"height":200}`)
	if _, err := stale.Run(context.Background()); err == nil {
		t.Fatal("a click prepared on the replaced screenshot ran")
	}
	onZoom := d.prepare(t, "click", `{"x":240,"y":150}`)
	if _, err := onZoom.Run(context.Background()); err != nil {
		t.Fatalf("click on the zoom: %v", err)
	}
	moved := d.prepare(t, "click", `{"x":240,"y":150}`)
	layout := fake.Outputs()
	layout[0].Logical.X = 10
	d.scr.Layout = layout
	if _, err := moved.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("click on the zoom after the output moved: %v", err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "click 960,600 left x1" {
		t.Fatalf("input %v", got)
	}
}

func TestAnnotateOnZoom(t *testing.T) {
	c := newConvDeps(t)
	c.shoot(t, "")
	c.run(t, "screenshot", `{"x":640,"y":400,"width":320,"height":200}`)
	c.run(t, "annotate", `{"kind":"rect","x":0,"y":0,"width":240,"height":150}`)
	c.run(t, "annotate", `{"kind":"arrow","x":0,"y":0,"x2":479,"y2":299}`)
	anns := c.ann.Annotations()
	if len(anns) != 2 {
		t.Fatalf("%d annotations", len(anns))
	}
	wantRect(t, anns[0].Rect, 768, 480, 192, 120)
	wantPoint(t, anns[1].From, 768, 480)
	wantPoint(t, anns[1].To, 768+479*0.8, 480+299*0.8)
	// The zoomed image bounds limit annotations too.
	if _, err := c.reg.Prepare(context.Background(), "annotate", json.RawMessage(`{"kind":"rect","x":400,"y":0,"width":100,"height":10}`)); err == nil {
		t.Fatal("an annotation past the zoomed image was accepted")
	}
}

// Browser tab screenshots never become desktop shots: they neither feed nor disturb a zoom.
func TestZoomIgnoresBrowserScreenshots(t *testing.T) {
	// Built here: the handler runs on the bridge's goroutine, where t must not fail the test.
	tab := screenshotResult(t, "tab", testPNG(t, 1400, 700), "image/png")
	f := startFakeBrowser(t, func(string, json.RawMessage) (json.RawMessage, error) {
		return tab, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	scr := &fake.Screen{}
	in := &fake.Input{}
	reg, err := New(Dependencies{Screen: scr, Input: in, Browser: f.bridge})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	run := func(name, args string) (mcp.CallResult, error) {
		p, err := reg.Prepare(ctx, name, json.RawMessage(args))
		if err != nil {
			return mcp.CallResult{}, err
		}
		return p.Run(ctx)
	}
	if _, err := run("browser_screenshot", `{}`); err != nil {
		t.Fatal(err)
	}
	if _, err := run("screenshot", `{"x":0,"y":0,"width":100,"height":100}`); err == nil {
		t.Fatal("a zoom was grounded in a browser tab screenshot")
	}
	if _, err := run("screenshot", `{}`); err != nil {
		t.Fatal(err)
	}
	p, err := reg.Prepare(ctx, "screenshot", json.RawMessage(`{"x":640,"y":400,"width":320,"height":200}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run("browser_screenshot", `{}`); err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(ctx)
	if err != nil {
		t.Fatalf("zoom after a browser screenshot: %v", err)
	}
	if w, h := decodeImage(t, res); w != 480 || h != 300 {
		t.Fatalf("zoom %dx%d, want 480x300", w, h)
	}
	if _, err := run("click", `{"x":240,"y":150}`); err != nil {
		t.Fatal(err)
	}
	if got := in.Lines(); len(got) != 1 || got[0] != "click 960,600 left x1" {
		t.Fatalf("input %v", got)
	}
}

// recordShot itself refuses a zoom whose base shot was superseded, under the same lock that
// publishes, so no check-then-publish window remains after the run's own checks.
func TestRecordShotRefusesStaleZoomBase(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	d.reg.mu.Lock()
	base, gen := d.reg.shots["eDP-1"], d.reg.gen
	d.reg.mu.Unlock()
	d.shoot(t, "") // supersedes base
	zoomed := shot{rect: desktop.Rect{W: 10, H: 10}, out: base.out, scale: base.scale, w: 16, h: 16}
	if err := d.reg.recordShot(context.Background(), gen, "eDP-1", zoomed, base.rev); err == nil || !strings.Contains(err.Error(), "newer screenshot during the zoom") {
		t.Fatalf("stale base: err %v", err)
	}
	d.reg.mu.Lock()
	cur := d.reg.shots["eDP-1"]
	d.reg.mu.Unlock()
	if cur.w != 1280 || cur.rev == base.rev {
		t.Fatalf("the stale zoom replaced the newer shot: %+v", cur)
	}
	// The current revision is accepted; a base of 0 (a full screenshot) never checks.
	if err := d.reg.recordShot(context.Background(), gen, "eDP-1", zoomed, cur.rev); err != nil {
		t.Fatalf("current base: %v", err)
	}
	if err := d.reg.recordShot(context.Background(), gen, "DP-7", zoomed, 0); err != nil {
		t.Fatalf("full screenshot: %v", err)
	}
	// A base on an output with no shot at all is refused too.
	if err := d.reg.recordShot(context.Background(), gen, "HDMI-9", zoomed, cur.rev); err == nil {
		t.Fatal("zoom recorded on an output without a base shot")
	}
}
