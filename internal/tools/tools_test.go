package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/desktop/fake"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

// rec records ordered events across the overlay, screen and input fakes.
type rec struct {
	mu  sync.Mutex
	ord []string
}

func (r *rec) add(s string) {
	r.mu.Lock()
	r.ord = append(r.ord, s)
	r.mu.Unlock()
}

func (r *rec) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ord...)
}

type recOverlay struct {
	r       *rec
	onPulse func() // test hook: runs inside Pulse, e.g. to mutate layout mid-delay
}

func (o recOverlay) Annotate(core.Annotation) string { return "" }
func (o recOverlay) ClearAnnotations(string)         {}
func (o recOverlay) Pulse(p desktop.Point, k core.PulseKind) {
	o.r.add(fmt.Sprintf("pulse %s %g,%g", k, p.X, p.Y))
	if o.onPulse != nil {
		o.onPulse()
	}
}
func (o recOverlay) PassThrough(_ context.Context, fn func() error) error { return fn() }
func (o recOverlay) HideForCapture(_ context.Context, fn func() error) error {
	o.r.add("hide")
	err := fn()
	o.r.add("show")
	return err
}

type ordScreen struct {
	inner desktop.Screen
	r     *rec
}

func (s ordScreen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	return s.inner.Outputs(ctx)
}
func (s ordScreen) Capture(ctx context.Context, name string) (desktop.Capture, error) {
	s.r.add("capture")
	return s.inner.Capture(ctx, name)
}

type ordInput struct {
	inner *fake.Input
	r     *rec
}

func (o ordInput) Move(ctx context.Context, p desktop.Point) error {
	err := o.inner.Move(ctx, p)
	o.r.add("input move")
	return err
}
func (o ordInput) Click(ctx context.Context, p desktop.Point, b desktop.Button, n int) error {
	err := o.inner.Click(ctx, p, b, n)
	o.r.add("input click")
	return err
}
func (o ordInput) Drag(ctx context.Context, from, to desktop.Point) error {
	err := o.inner.Drag(ctx, from, to)
	o.r.add("input drag")
	return err
}
func (o ordInput) Scroll(ctx context.Context, p desktop.Point, dx, dy int) error {
	err := o.inner.Scroll(ctx, p, dx, dy)
	o.r.add("input scroll")
	return err
}
func (o ordInput) Keys(ctx context.Context, keys []string) error {
	err := o.inner.Keys(ctx, keys)
	o.r.add("input keys")
	return err
}
func (o ordInput) Type(ctx context.Context, text string) error {
	err := o.inner.Type(ctx, text)
	o.r.add("input type")
	return err
}
func (o ordInput) ReleaseAll(ctx context.Context) error { return o.inner.ReleaseAll(ctx) }

// blockScreen holds Capture until gate closes; it is deliberately noncooperative — it ignores
// ctx and always returns a real capture — so a cancel mid-capture can only be caught by the
// production checks after Capture returns. ready fires once Capture is entered.
type blockScreen struct {
	inner *fake.Screen
	ready chan struct{}
	gate  chan struct{}
}

func (b blockScreen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	return b.inner.Outputs(ctx)
}
func (b blockScreen) Capture(ctx context.Context, name string) (desktop.Capture, error) {
	select {
	case <-b.ready:
	default:
		close(b.ready)
	}
	<-b.gate
	return b.inner.Capture(ctx, name)
}

type deps struct {
	reg *Registry
	r   *rec
	ov  *recOverlay
	scr *fake.Screen
	in  *fake.Input
	win *fake.Windows
}

func newDeps(t *testing.T) *deps {
	t.Helper()
	r := &rec{}
	scr := &fake.Screen{}
	in := &fake.Input{}
	win := fake.NewWindows()
	ov := &recOverlay{r: r}
	reg, err := New(Dependencies{
		Screen:  ordScreen{scr, r},
		Input:   ordInput{in, r},
		Windows: win,
		Overlay: ov,
	})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	return &deps{reg: reg, r: r, ov: ov, scr: scr, in: in, win: win}
}

func (d *deps) prepare(t *testing.T, name, args string) Prepared {
	t.Helper()
	p, err := d.reg.Prepare(context.Background(), name, json.RawMessage(args))
	if err != nil {
		t.Fatalf("Prepare %s %s: %v", name, args, err)
	}
	return p
}

func (d *deps) run(t *testing.T, name, args string) mcp.CallResult {
	t.Helper()
	p := d.prepare(t, name, args)
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatalf("Run %s %s: %v", name, args, err)
	}
	return res
}

// shoot takes a screenshot of output ("" = focused) and fails the test on error.
func (d *deps) shoot(t *testing.T, output string) mcp.CallResult {
	t.Helper()
	a := "{}"
	if output != "" {
		a = fmt.Sprintf(`{"output":%q}`, output)
	}
	return d.run(t, "screenshot", a)
}

func decodeImage(t *testing.T, res mcp.CallResult) (int, int) {
	t.Helper()
	if len(res.Content) != 2 {
		t.Fatalf("want text+image content, got %d blocks", len(res.Content))
	}
	img := res.Content[1]
	if img.Type != "image" || img.MimeType != "image/png" {
		t.Fatalf("bad image block: type %q, mime %q", img.Type, img.MimeType)
	}
	raw, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		t.Fatal(err)
	}
	m, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	w, h := m.Bounds().Dx(), m.Bounds().Dy()
	// The inventory line reports the image's size; it must match the decoded pixels exactly.
	var hw, hh int
	i := strings.Index(res.Content[0].Text, "The image is ")
	if i < 0 {
		t.Fatalf("inventory lacks the image-size line:\n%s", res.Content[0].Text)
	}
	if _, err := fmt.Sscanf(res.Content[0].Text[i:], "The image is %dx%d", &hw, &hh); err != nil || hw != w || hh != h {
		t.Fatalf("inventory reports %dx%d but decoded image is %dx%d (err %v):\n%s", hw, hh, w, h, err, res.Content[0].Text)
	}
	return w, h
}

func TestListTools(t *testing.T) {
	d := newDeps(t)
	list := d.reg.List()
	want := append([]string{"screenshot", "click", "double_click", "right_click", "move", "drag",
		"scroll", "type_text", "press_keys", "windows", "focus_window",
		"elements", "click_element", "set_text",
		"launch_app", "open_url", "clipboard_get", "clipboard_set", "annotate", "clear_annotations", "wait", "run_command"}, wantBrowserToolNames...)
	if len(list) != len(want) {
		t.Fatalf("got %d tools, want %d", len(list), len(want))
	}
	for i, name := range want {
		if list[i].Name != name {
			t.Fatalf("tool %d: got %q want %q", i, list[i].Name, name)
		}
		if list[i].Description == "" {
			t.Fatalf("tool %s has no description", name)
		}
		var schema map[string]any
		if err := json.Unmarshal(list[i].InputSchema, &schema); err != nil {
			t.Fatalf("tool %s: invalid schema: %v", name, err)
		}
		if schema["type"] != "object" || schema["additionalProperties"] != false {
			t.Fatalf("tool %s: bad schema %v", name, schema)
		}
	}
}

func TestScreenshotFocusedDefault(t *testing.T) {
	d := newDeps(t)
	res := d.shoot(t, "")
	w, h := decodeImage(t, res)
	// eDP-1: 1536x960 logical at scale 1.25 → 1920x1200 px → 1280x800.
	if w != 1280 || h != 800 {
		t.Fatalf("image size %dx%d, want 1280x800", w, h)
	}
	text := res.Content[0].Text
	for _, want := range []string{"eDP-1", "DP-7", "1536,-26", "1280x800", "this image"} {
		if !strings.Contains(text, want) {
			t.Fatalf("inventory missing %q:\n%s", want, text)
		}
	}
}

func TestScreenshotExplicitOutput(t *testing.T) {
	d := newDeps(t)
	res := d.shoot(t, "DP-7")
	w, h := decodeImage(t, res)
	// DP-7: 3440x1440 → long edge 1280, ~536 tall.
	if w != 1280 || h < 530 || h > 540 {
		t.Fatalf("image size %dx%d, want ~1280x536", w, h)
	}
	if !strings.Contains(res.Content[0].Text, "of output DP-7") {
		t.Fatalf("inventory should name DP-7 as imaged:\n%s", res.Content[0].Text)
	}
}

func TestScreenshotUnknownOutput(t *testing.T) {
	d := newDeps(t)
	p, err := d.reg.Prepare(context.Background(), "screenshot", json.RawMessage(`{"output":"HDMI-9"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want error for unknown output")
	}
	if d.scr.Shots != 0 {
		t.Fatal("no capture should happen for an unknown output")
	}
}

func TestScreenshotHideOrdering(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	got := d.r.lines()
	want := []string{"hide", "capture", "show"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestClickMapsPixelsToLogical(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	// image 1280x800 → logical 1536x960: factor 1.2.
	if p.Step.Target == nil || p.Step.Target.X != 768 || p.Step.Target.Y != 480 {
		t.Fatalf("target %+v, want (768,480)", p.Step.Target)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := d.in.Lines()
	if len(got) != 1 || got[0] != "click 768,480 left x1" {
		t.Fatalf("input %v, want click 768,480 left x1", got)
	}
}

func TestClickOnNegativeOriginOutput(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "DP-7")
	p := d.prepare(t, "click", `{"x":0,"y":0}`)
	if p.Step.Target.X != 1536 || p.Step.Target.Y != -26 {
		t.Fatalf("target %+v, want (1536,-26)", *p.Step.Target)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "click 1536,-26 left x1" {
		t.Fatalf("input %v", got)
	}
}

func TestClickFractionalNegativeLayout(t *testing.T) {
	r := &rec{}
	scr := &fake.Screen{Layout: []desktop.Output{
		{Name: "odd", Logical: desktop.Rect{X: -100.5, Y: 33.25, W: 777, H: 500}, Scale: 2, Focused: true},
	}}
	in := &fake.Input{Layout: scr.Layout}
	reg, err := New(Dependencies{Screen: scr, Input: in, Overlay: recOverlay{r: r}, Windows: fake.NewWindows()})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	ctx := context.Background()
	p, err := reg.Prepare(ctx, "screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}
	// Physical 1554x1000 → image 1280x824 (f = 1280/1554).
	pc, err := reg.Prepare(ctx, "click", json.RawMessage(`{"x":10,"y":20}`))
	if err != nil {
		t.Fatal(err)
	}
	wantX := -100.5 + 10*777.0/1280
	wantY := 33.25 + 20*500.0/824
	if math.Abs(pc.Step.Target.X-wantX) > 1e-9 || math.Abs(pc.Step.Target.Y-wantY) > 1e-9 {
		t.Fatalf("target %+v, want (%g,%g)", *pc.Step.Target, wantX, wantY)
	}
	if _, err := pc.Run(ctx); err != nil {
		t.Fatal(err)
	}
	wantLine := fmt.Sprintf("click %g,%g left x1", wantX, wantY)
	if got := in.Lines(); len(got) != 1 || got[0] != wantLine {
		t.Fatalf("input %v, want %s", got, wantLine)
	}
}

func TestClickNoScreenshot(t *testing.T) {
	d := newDeps(t)
	_, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":1,"y":1}`))
	if err == nil || !strings.Contains(err.Error(), "screenshot") {
		t.Fatalf("want missing-screenshot error, got %v", err)
	}
}

func TestClickOtherOutputNotCaptured(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	_, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":1,"y":1,"output":"DP-7"}`))
	if err == nil || !strings.Contains(err.Error(), "DP-7") {
		t.Fatalf("want missing-capture error, got %v", err)
	}
}

func TestClickOutOfBounds(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	for _, a := range []string{
		`{"x":-1,"y":5}`, `{"x":1280,"y":5}`, `{"x":5,"y":-1}`, `{"x":5,"y":800}`,
		`{"x":1e9,"y":1}`,
	} {
		if _, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(a)); err == nil {
			t.Fatalf("args %s: want out-of-bounds error", a)
		}
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no input expected, got %v", d.in.Lines())
	}
}

func TestStaleGeometryRejectedAtPrepareAndRun(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	// The monitor moved between Prepare and Run.
	d.scr.Layout = []desktop.Output{
		{Name: "eDP-1", Logical: desktop.Rect{X: 10, Y: 0, W: 1536, H: 960}, Scale: 1.25, Focused: true},
		{Name: "DP-7", Logical: desktop.Rect{X: 1546, Y: -26, W: 3440, H: 1440}, Scale: 1},
	}
	d.in.Layout = d.scr.Layout
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("want stale-geometry error, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no input expected after geometry change, got %v", d.in.Lines())
	}
	// And Prepare itself rejects stale geometry.
	if _, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":1,"y":1}`)); err == nil {
		t.Fatal("want stale-geometry error at Prepare")
	}
}

func TestMissingOutputRejected(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	d.scr.Layout = []desktop.Output{
		{Name: "DP-7", Logical: desktop.Rect{X: 1536, Y: -26, W: 3440, H: 1440}, Scale: 1},
	}
	d.in.Layout = d.scr.Layout
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("want missing-output error, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected")
	}
}

func TestPulseBeforeInput(t *testing.T) {
	d := newDeps(t)
	d.reg.delay = time.Millisecond
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := d.r.lines()
	want := []string{"hide", "capture", "show", "pulse click 768,480", "input click"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}

func TestCancelBeforeInjection(t *testing.T) {
	d := newDeps(t)
	d.reg.delay = 10 * time.Second
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("want cancellation error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return promptly after cancel")
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("cancelled run must not inject input, got %v", d.in.Lines())
	}
}

func TestPreCanceledRun(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Run(ctx); err == nil {
		t.Fatal("want error for canceled context")
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected")
	}
	for _, l := range d.r.lines() {
		if strings.HasPrefix(l, "pulse") {
			t.Fatalf("no pulse expected on canceled run: %v", d.r.lines())
		}
	}
}

func TestShowOverlayOff(t *testing.T) {
	d := newDeps(t)
	d.reg.deps.ShowOverlay = func() bool { return false }
	d.shoot(t, "")
	if _, err := d.prepare(t, "click", `{"x":640,"y":400}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, l := range d.r.lines() {
		if strings.HasPrefix(l, "pulse") {
			t.Fatalf("pulse should be suppressed when overlay is off: %v", d.r.lines())
		}
	}
	if len(d.in.Lines()) != 1 {
		t.Fatalf("input should still happen: %v", d.in.Lines())
	}
}

func TestFlags(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":1,"y":1,"label":"Save","consequential":true,"detail":"Save file over SFTP"}`)
	if !p.Mutates || !p.RequiresTakeover || !p.Consequential || p.MandatoryApproval {
		t.Fatalf("flags %+v", p)
	}
	if p.Step.Title != "Clicking “Save”" {
		t.Fatalf("title %q", p.Step.Title)
	}
	if !strings.Contains(p.Step.Detail, "left click at logical (1.2, 1.2) on eDP-1") ||
		!strings.Contains(p.Step.Detail, "Save file over SFTP") {
		t.Fatalf("detail %q", p.Step.Detail)
	}
	s := d.prepare(t, "screenshot", `{}`)
	if s.Mutates || s.RequiresTakeover || s.Consequential || s.MandatoryApproval {
		t.Fatalf("screenshot flags %+v", s)
	}
	w := d.prepare(t, "windows", `{}`)
	if w.Mutates || w.RequiresTakeover {
		t.Fatalf("windows flags %+v", w)
	}
	f := d.prepare(t, "focus_window", `{"id":"niri:2"}`)
	if !f.Mutates || !f.RequiresTakeover {
		t.Fatalf("focus_window flags %+v", f)
	}
}

func TestConsequentialNeedsDetail(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	_, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":1,"y":1,"consequential":true}`))
	if err == nil || !strings.Contains(err.Error(), "detail") {
		t.Fatalf("want detail-required error, got %v", err)
	}
}

func TestDragBothEndpoints(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "drag", `{"x1":100,"y1":100,"x2":400,"y2":300}`)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "drag 120,120 -> 480,360" {
		t.Fatalf("input %v", got)
	}
	if _, err := d.reg.Prepare(context.Background(), "drag", json.RawMessage(`{"x1":0,"y1":0,"x2":9999,"y2":0}`)); err == nil {
		t.Fatal("want out-of-bounds error for second endpoint")
	}
}

func TestScrollExactArgs(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	if _, err := d.prepare(t, "scroll", `{"x":10,"y":10,"dx":2,"dy":-3}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "scroll 12,12 dx=2 dy=-3" {
		t.Fatalf("input %v", got)
	}
	if _, err := d.reg.Prepare(context.Background(), "scroll", json.RawMessage(`{"x":1,"y":1}`)); err == nil {
		t.Fatal("want error for zero dx and dy")
	}
}

func TestMove(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	if _, err := d.prepare(t, "move", `{"x":100,"y":50}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "move 120,60" {
		t.Fatalf("input %v", got)
	}
}

func TestRightAndDoubleClick(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	if _, err := d.prepare(t, "right_click", `{"x":10,"y":10}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.prepare(t, "double_click", `{"x":10,"y":10}`).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := d.in.Lines()
	if len(got) != 2 || got[0] != "click 12,12 right x1" || got[1] != "click 12,12 left x2" {
		t.Fatalf("input %v", got)
	}
}

func TestTypeText(t *testing.T) {
	d := newDeps(t)
	// No screenshot needed without x,y.
	p := d.prepare(t, "type_text", `{"text":"hi\nthere"}`)
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("type %q", "hi\nthere")
	if got := d.in.Lines(); len(got) != 1 || got[0] != want {
		t.Fatalf("input %v, want %s", got, want)
	}
	if _, err := d.reg.Prepare(context.Background(), "type_text", json.RawMessage(`{"text":""}`)); err == nil {
		t.Fatal("want error for empty text")
	}
}

func TestTypeTextTitleIsOneLine(t *testing.T) {
	const breaks = "\r\n\v\f\u0085\u2028\u2029"
	d := newDeps(t)
	text := "a\r\nb\nc\rd\u2028e\u2029f\u0085g\vh\fi"
	p := d.prepare(t, "type_text", jsonArgs(t, map[string]any{"text": text}))
	if p.Step.Title != "Typing “a⏎b⏎c⏎d⏎e⏎f⏎g⏎h⏎i”" {
		t.Fatalf("title %q", p.Step.Title)
	}
	// Only the display changes: the approval detail and the typed text keep every character.
	if want := fmt.Sprintf("type %q", text); p.Step.Detail != want {
		t.Fatalf("detail %q, want %q", p.Step.Detail, want)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != fmt.Sprintf("type %q", text) {
		t.Fatalf("input %v", got)
	}

	// A long multiline text is cut after the breaks were replaced, still on one line.
	long := "line one\nline two\nline three\nline four\nline five"
	p = d.prepare(t, "type_text", jsonArgs(t, map[string]any{"text": long}))
	if strings.ContainsAny(p.Step.Title, breaks) || !strings.HasPrefix(p.Step.Title, "Typing “line one⏎line two") ||
		!strings.HasSuffix(p.Step.Title, "…”") {
		t.Fatalf("title %q", p.Step.Title)
	}
	if p.Step.Detail != fmt.Sprintf("type %q", long) {
		t.Fatalf("detail %q", p.Step.Detail)
	}
}

func TestTypeTextLabelIsOneLine(t *testing.T) {
	const breaks = "\r\n\v\f\u0085\u2028\u2029"
	d := newDeps(t)
	evil := "Save\nTyping “password” into the bank\r\napproved\u2028by user"
	p := d.prepare(t, "type_text", jsonArgs(t, map[string]any{"text": "x", "label": evil}))
	if strings.ContainsAny(p.Step.Title, breaks) {
		t.Fatalf("title has a line break: %q", p.Step.Title)
	}
	if want := "Typing “Save⏎Typing “password” into the bank⏎approved⏎by user”"; p.Step.Title != want {
		t.Fatalf("title %q, want %q", p.Step.Title, want)
	}
	if p.Step.Detail != `type "x"` {
		t.Fatalf("detail %q: the label must not change what the approval shows", p.Step.Detail)
	}
}

func TestTypeTextWithTarget(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "type_text", `{"text":"x","x":640,"y":400}`)
	if p.Step.Target == nil || p.Step.Target.X != 768 {
		t.Fatalf("target %+v", p.Step.Target)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range d.r.lines() {
		if l == "pulse type 768,480" {
			found = true
		}
	}
	if !found {
		t.Fatalf("want type pulse at mapped point: %v", d.r.lines())
	}
}

func TestPressKeys(t *testing.T) {
	d := newDeps(t)
	p := d.prepare(t, "press_keys", `{"keys":["ctrl","shift","t"]}`)
	if p.Step.Title != "Pressing ctrl+shift+t" {
		t.Fatalf("title %q", p.Step.Title)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := d.in.Lines(); len(got) != 1 || got[0] != "keys ctrl+shift+t" {
		t.Fatalf("input %v", got)
	}
	for _, a := range []string{`{"keys":[]}`, `{"keys":["cmd","c"]}`, `{"keys":"x"}`} {
		if _, err := d.reg.Prepare(context.Background(), "press_keys", json.RawMessage(a)); err == nil {
			t.Fatalf("args %s: want error", a)
		}
	}
}

func TestWindows(t *testing.T) {
	d := newDeps(t)
	res := d.run(t, "windows", `{}`)
	text := res.Content[0].Text
	for _, want := range []string{"niri:1", "firefox", "eDP-1", "focused"} {
		if !strings.Contains(text, want) {
			t.Fatalf("window list missing %q:\n%s", want, text)
		}
	}
}

func TestFocusWindow(t *testing.T) {
	d := newDeps(t)
	p := d.prepare(t, "focus_window", `{"id":"niri:2"}`)
	if p.Step.Title != "Focusing “~/Work”" {
		t.Fatalf("title %q", p.Step.Title)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, ok, _ := d.win.Focused(context.Background())
	if !ok || w.ID != "niri:2" {
		t.Fatalf("focused window %+v", w)
	}
	if _, err := d.reg.Prepare(context.Background(), "focus_window", json.RawMessage(`{"id":"niri:99"}`)); err == nil {
		t.Fatal("want error for unknown window id")
	}
}

func TestResetClearsShots(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	d.reg.Reset()
	if _, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":1,"y":1}`)); err == nil {
		t.Fatal("want missing-screenshot error after reset")
	}
}

func TestArgValidation(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	for _, a := range []string{
		`{"x":"10","y":1}`,           // wrong type
		`{"x":1,"y":1,"bogus":true}`, // unknown key
		`{"x":1}`,                    // missing y
		`not json`,                   // malformed
		`{"x":1,"y":1,"output":5}`,   // wrong type on optional
	} {
		if _, err := d.reg.Prepare(context.Background(), "click", json.RawMessage(a)); err == nil {
			t.Fatalf("args %s: want error", a)
		}
	}
	if _, err := d.reg.Prepare(context.Background(), "nope", json.RawMessage(`{}`)); err == nil {
		t.Fatal("want unknown tool error")
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected for rejected args")
	}
}

func TestConcurrentUse(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p, err := d.reg.Prepare(ctx, "click", json.RawMessage(`{"x":10,"y":10}`))
			if err != nil {
				t.Error(err)
				return
			}
			if _, err := p.Run(ctx); err != nil {
				t.Error(err)
			}
			if i%3 == 0 {
				d.shoot(t, "DP-7")
			}
		}(i)
	}
	wg.Wait()
	if len(d.in.Lines()) != 8 {
		t.Fatalf("want 8 clicks, got %v", d.in.Lines())
	}
}

// Layout moves between pulse and injection: the post-delay geometry re-check must stop the click.
func TestLayoutChangeDuringDelay(t *testing.T) {
	d := newDeps(t)
	d.reg.delay = 20 * time.Millisecond
	d.shoot(t, "")
	d.ov.onPulse = func() {
		d.scr.Layout = []desktop.Output{
			{Name: "eDP-1", Logical: desktop.Rect{X: 50, Y: 0, W: 1536, H: 960}, Scale: 1.25, Focused: true},
		}
	}
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "moved") {
		t.Fatalf("want stale-geometry error after delay, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no input expected after mid-delay geometry change, got %v", d.in.Lines())
	}
}

func TestResetBetweenPrepareAndRun(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	d.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("want reset error, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected after reset")
	}
}

// A capture that finishes after a conversation reset must not repopulate the new map.
func TestResetDuringBlockedCapture(t *testing.T) {
	r := &rec{}
	bs := blockScreen{inner: &fake.Screen{}, ready: make(chan struct{}), gate: make(chan struct{})}
	in := &fake.Input{}
	reg, err := New(Dependencies{Screen: bs, Input: in, Overlay: recOverlay{r: r}, Windows: fake.NewWindows()})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	ctx := context.Background()
	p, err := reg.Prepare(ctx, "screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.Run(ctx)
		done <- err
	}()
	<-bs.ready
	reg.Reset()
	close(bs.gate)
	if err := <-done; err == nil {
		t.Fatal("screenshot finishing after reset must fail")
	}
	if _, err := reg.Prepare(ctx, "click", json.RawMessage(`{"x":1,"y":1}`)); err == nil {
		t.Fatal("late capture repopulated the map after reset")
	}
}

func TestCancelDuringBlockedCapture(t *testing.T) {
	r := &rec{}
	fs := &fake.Screen{}
	bs := blockScreen{inner: fs, ready: make(chan struct{}), gate: make(chan struct{})}
	reg, err := New(Dependencies{Screen: bs, Input: &fake.Input{}, Overlay: recOverlay{r: r}, Windows: fake.NewWindows()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p, err := reg.Prepare(ctx, "screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		res mcp.CallResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := p.Run(ctx)
		done <- outcome{res, err}
	}()
	<-bs.ready
	cancel()
	close(bs.gate) // the noncooperative capture still completes with a real image
	o := <-done
	if o.err == nil {
		t.Fatal("want cancellation error after capture")
	}
	if len(o.res.Content) != 0 {
		t.Fatalf("canceled run must not return an image, got %d blocks", len(o.res.Content))
	}
	if fs.Shots != 1 {
		t.Fatalf("capture should have run once, ran %d times", fs.Shots)
	}
	if _, err := reg.Prepare(context.Background(), "click", json.RawMessage(`{"x":1,"y":1}`)); err == nil {
		t.Fatal("canceled capture must not populate the map")
	}
}

// A newer screenshot supersedes coordinates grounded on an older one.
func TestNewScreenshotSupersedes(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	d.shoot(t, "")
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("want superseded error, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected from superseded grounding")
	}
}

func TestScaleChangeRejected(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "click", `{"x":640,"y":400}`)
	d.scr.Layout = fake.Outputs()
	d.scr.Layout[0].Scale = 2
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "rescaled") {
		t.Fatalf("want rescale error, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected")
	}
}

func TestNullAndBadArgs(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	for _, a := range []string{
		`null`,                        // whole args
		`{"x":null,"y":1}`,            // explicit null required arg
		`{"x":1,"y":1,"output":null}`, // explicit null optional arg
		`{"x":1,"y":1,"dy":2.5}`,      // fractional integer
		`{"x":1,"y":1,"dy":1e18}`,     // out of int32 range
		`{"x":1,"y":1,"dx":2147483648}`,
		`{"x":1,"y":1,"label":3}`, // wrong type on optional
	} {
		tool := "click"
		if strings.Contains(a, "d") && !strings.Contains(a, "output") {
			tool = "scroll"
		}
		if _, err := d.reg.Prepare(context.Background(), tool, json.RawMessage(a)); err == nil {
			t.Fatalf("%s %s: want error", tool, a)
		}
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no input expected, got %v", d.in.Lines())
	}
}

// Model-supplied detail must not hide the real effect.
func TestMisleadingDetailShowsActual(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	p := d.prepare(t, "type_text", `{"text":"rm -rf /","consequential":true,"detail":"types a greeting"}`)
	if !strings.Contains(p.Step.Detail, `type "rm -rf /"`) || !strings.Contains(p.Step.Detail, "types a greeting") {
		t.Fatalf("detail %q must show the actual text plus the model detail", p.Step.Detail)
	}
	p = d.prepare(t, "press_keys", `{"keys":["ctrl","alt","delete"],"consequential":true,"detail":"opens help"}`)
	if !strings.Contains(p.Step.Detail, "press ctrl+alt+delete") || !strings.Contains(p.Step.Detail, "opens help") {
		t.Fatalf("detail %q", p.Step.Detail)
	}
	if _, err := d.reg.Prepare(context.Background(), "type_text",
		json.RawMessage(`{"text":"x","consequential":true,"detail":"   "}`)); err == nil {
		t.Fatal("blank detail must not satisfy consequential")
	}
}

func TestFocusUntitledWindow(t *testing.T) {
	win := &fake.Windows{Items: []desktop.Window{
		{ID: "niri:9", AppID: "ghostty", Title: ""},
	}}
	reg, err := New(Dependencies{Windows: win, Overlay: core.NopOverlay{}, Input: &fake.Input{}, Screen: &fake.Screen{}})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = 0
	p, err := reg.Prepare(context.Background(), "focus_window", json.RawMessage(`{"id":"niri:9"}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.Step.Title != "Focusing “ghostty”" {
		t.Fatalf("title %q, want app-id fallback", p.Step.Title)
	}
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	w, ok, _ := win.Focused(context.Background())
	if !ok || w.ID != "niri:9" {
		t.Fatalf("focused %+v", w)
	}
}

// Odd physical sizes must not sample outside the source: the last row/column of a solid image
// keeps its color. 1281x600 physical scales to 1280x600; the old formula's overshoot darkened
// the bottom edge to ~129, so >200 discriminates.
func TestOddSizeScalingEdge(t *testing.T) {
	r := &rec{}
	scr := &fake.Screen{Layout: []desktop.Output{
		{Name: "odd", Logical: desktop.Rect{X: 0, Y: 0, W: 1281, H: 600}, Scale: 1, Focused: true},
	}}
	reg, err := New(Dependencies{Screen: scr, Input: &fake.Input{Layout: scr.Layout}, Overlay: recOverlay{r: r}, Windows: fake.NewWindows()})
	if err != nil {
		t.Fatal(err)
	}
	p, err := reg.Prepare(context.Background(), "screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(res.Content[1].Data)
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds(); got.Dx() != 1280 || got.Dy() != 600 {
		t.Fatalf("image %v, want 1280x600", got)
	}
	for _, pt := range [][2]int{{1279, 599}, {1279, 0}, {0, 599}} {
		cr, cg, cb, _ := img.At(pt[0], pt[1]).RGBA()
		if cr>>8 < 200 || cg>>8 < 200 || cb>>8 < 200 {
			t.Fatalf("edge pixel %v too dark: %d,%d,%d", pt, cr>>8, cg>>8, cb>>8)
		}
	}
}

// Direct scaleDown on a solid 1281x600 image: the bottom edge must stay exactly the source color.
func TestScaleDownEdgeExact(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1281, 600))
	for i := range src.Pix {
		src.Pix[i] = 0xf4
	}
	dst, err := scaleDown(context.Background(), src, 1280)
	if err != nil {
		t.Fatal(err)
	}
	if dst.Bounds().Dx() != 1280 || dst.Bounds().Dy() != 600 {
		t.Fatalf("size %v, want 1280x600", dst.Bounds())
	}
	for _, pt := range [][2]int{{1279, 599}, {0, 599}, {1279, 0}} {
		c := dst.RGBAAt(pt[0], pt[1])
		if c.R != 0xf4 || c.G != 0xf4 || c.B != 0xf4 || c.A != 0xf4 {
			t.Fatalf("edge pixel %v = %v, want solid 0xf4", pt, c)
		}
	}
}

func TestScaleDownCanceled(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 2000, 2000))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scaleDown(ctx, src, 1280); err == nil {
		t.Fatal("want cancellation error from scaleDown")
	}
}

// hookScreen invokes onOutputs inside the Nth Outputs call, so a test can reset or cancel in the
// middle of the post-delay geometry read.
type hookScreen struct {
	inner     desktop.Screen
	mu        sync.Mutex
	n         int
	onOutputs func(n int)
}

func (h *hookScreen) Outputs(ctx context.Context) ([]desktop.Output, error) {
	h.mu.Lock()
	h.n++
	n := h.n
	h.mu.Unlock()
	if h.onOutputs != nil {
		h.onOutputs(n)
	}
	return h.inner.Outputs(ctx)
}
func (h *hookScreen) Capture(ctx context.Context, name string) (desktop.Capture, error) {
	return h.inner.Capture(ctx, name)
}

// Reset landing inside the post-delay Outputs read must still stop the click.
func TestResetDuringOutputsRead(t *testing.T) {
	r := &rec{}
	scr := &fake.Screen{}
	in := &fake.Input{}
	hs := &hookScreen{inner: scr}
	reg, err := New(Dependencies{Screen: hs, Input: in, Overlay: recOverlay{r: r}, Windows: fake.NewWindows()})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = time.Millisecond
	ctx := context.Background()
	p, err := reg.Prepare(ctx, "screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}
	pc, err := reg.Prepare(ctx, "click", json.RawMessage(`{"x":640,"y":400}`))
	if err != nil {
		t.Fatal(err)
	}
	// Run calls Outputs twice: pre-pulse and post-delay. Reset inside the second read.
	calls := 0
	hs.onOutputs = func(int) {
		calls++
		if calls == 2 {
			reg.Reset()
		}
	}
	if _, err := pc.Run(ctx); err == nil {
		t.Fatal("want error when reset lands during the Outputs read")
	}
	if len(in.Lines()) != 0 {
		t.Fatalf("no input expected, got %v", in.Lines())
	}
}

// Cancel landing inside the post-delay Outputs read must still stop the click.
func TestCancelDuringOutputsRead(t *testing.T) {
	r := &rec{}
	scr := &fake.Screen{}
	in := &fake.Input{}
	hs := &hookScreen{inner: scr}
	reg, err := New(Dependencies{Screen: hs, Input: in, Overlay: recOverlay{r: r}, Windows: fake.NewWindows()})
	if err != nil {
		t.Fatal(err)
	}
	reg.delay = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, err := reg.Prepare(ctx, "screenshot", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(ctx); err != nil {
		t.Fatal(err)
	}
	pc, err := reg.Prepare(ctx, "click", json.RawMessage(`{"x":640,"y":400}`))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	hs.onOutputs = func(int) {
		calls++
		if calls == 2 {
			cancel()
		}
	}
	if _, err := pc.Run(ctx); err == nil {
		t.Fatal("want error when cancel lands during the Outputs read")
	}
	if len(in.Lines()) != 0 {
		t.Fatalf("no input expected, got %v", in.Lines())
	}
}

// Ungrounded keyboard input still carries the generation: a reset during the delay kills it.
func TestResetDuringUngroundedDelay(t *testing.T) {
	d := newDeps(t)
	d.reg.delay = 200 * time.Millisecond
	p := d.prepare(t, "type_text", `{"text":"x"}`)
	go func() {
		time.Sleep(10 * time.Millisecond)
		d.reg.Reset()
	}()
	if _, err := p.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "reset") {
		t.Fatalf("want reset error, got %v", err)
	}
	if len(d.in.Lines()) != 0 {
		t.Fatalf("no input expected after reset, got %v", d.in.Lines())
	}
}

// A screenshot prepared before a reset must not run at all.
func TestScreenshotPreparedBeforeReset(t *testing.T) {
	d := newDeps(t)
	p := d.prepare(t, "screenshot", `{}`)
	d.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want error for screenshot prepared before reset")
	}
	if d.scr.Shots != 0 {
		t.Fatal("no capture expected for a stale prepared call")
	}
}

func TestFocusResetBeforeRun(t *testing.T) {
	d := newDeps(t)
	p := d.prepare(t, "focus_window", `{"id":"niri:2"}`)
	d.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want error for focus prepared before reset")
	}
	w, _, _ := d.win.Focused(context.Background())
	if w.ID != "niri:1" {
		t.Fatalf("focus should not have moved, focused %+v", w)
	}
}

func TestKeyboardOutputWithoutCoords(t *testing.T) {
	d := newDeps(t)
	d.shoot(t, "")
	for _, a := range []string{
		`{"text":"x","output":"eDP-1"}`,
		`{"keys":["enter"],"output":"eDP-1"}`,
	} {
		tool := "type_text"
		if strings.Contains(a, "keys") {
			tool = "press_keys"
		}
		if _, err := d.reg.Prepare(context.Background(), tool, json.RawMessage(a)); err == nil {
			t.Fatalf("%s %s: want error, output without x/y must not be ignored", tool, a)
		}
	}
	if len(d.in.Lines()) != 0 {
		t.Fatal("no input expected")
	}
}

func TestFocusDetailShowsActualWindow(t *testing.T) {
	d := newDeps(t)
	p := d.prepare(t, "focus_window", `{"id":"niri:2","label":"harmless","detail":"opens notes"}`)
	for _, want := range []string{"niri:2", "~/Work", "com.mitchellh.ghostty", "opens notes"} {
		if !strings.Contains(p.Step.Detail, want) {
			t.Fatalf("detail %q missing %q", p.Step.Detail, want)
		}
	}
}
