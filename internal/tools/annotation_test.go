package tools

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
)

// annOverlay records annotations and clears; ids are ann-1, ann-2, …
type annOverlay struct {
	mu     sync.Mutex
	anns   []core.Annotation
	clears []string
	blank  bool // answer Annotate with "" like core.NopOverlay: nothing was drawn
}

func (o *annOverlay) Annotate(a core.Annotation) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.blank {
		return ""
	}
	o.anns = append(o.anns, a)
	return fmt.Sprintf("ann-%d", len(o.anns))
}

func (o *annOverlay) ClearAnnotations(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.clears = append(o.clears, id)
}

func (o *annOverlay) Pulse(desktop.Point, core.PulseKind) {}

func (o *annOverlay) PassThrough(_ context.Context, fn func() error) error    { return fn() }
func (o *annOverlay) HideForCapture(_ context.Context, fn func() error) error { return fn() }

func (o *annOverlay) Annotations() []core.Annotation {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]core.Annotation(nil), o.anns...)
}

func (o *annOverlay) Clears() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.clears...)
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func wantRect(t *testing.T, got desktop.Rect, x, y, w, h float64) {
	t.Helper()
	if !near(got.X, x) || !near(got.Y, y) || !near(got.W, w) || !near(got.H, h) {
		t.Fatalf("rect %+v, want (%g, %g) %gx%g", got, x, y, w, h)
	}
}

func wantPoint(t *testing.T, got desktop.Point, x, y float64) {
	t.Helper()
	if !near(got.X, x) || !near(got.Y, y) {
		t.Fatalf("point %+v, want (%g, %g)", got, x, y)
	}
}

// annDeps is a registry with a screenshot taken: the image is 1280x800 for a 1536x960 output, so
// pixels map to logical coordinates by a factor of 1.2.
func annDeps(t *testing.T) *convDeps {
	t.Helper()
	c := newConvDeps(t)
	c.shoot(t, "")
	return c
}

func TestAnnotateBoxKinds(t *testing.T) {
	for _, kind := range []core.AnnotationKind{core.AnnCircle, core.AnnRect, core.AnnHighlight} {
		c := annDeps(t)
		p := c.prepare(t, "annotate", fmt.Sprintf(`{"kind":%q,"x":100,"y":100,"width":200,"height":100}`, kind))
		if got := c.ann.Annotations(); len(got) != 0 {
			t.Fatalf("%s: Prepare drew %d annotations", kind, len(got))
		}
		// Drawing needs no approval, but it is gated on takeover health like an effect.
		if p.Mutates || !p.RequiresTakeover || p.MandatoryApproval || p.Consequential {
			t.Fatalf("%s: flags %+v", kind, p)
		}
		if p.Step.Target == nil {
			t.Fatalf("%s: no target", kind)
		}
		wantPoint(t, *p.Step.Target, 240, 180) // centre of (120,120) 240x120
		res, err := p.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		anns := c.ann.Annotations()
		if len(anns) != 1 {
			t.Fatalf("%s: %d annotations", kind, len(anns))
		}
		a := anns[0]
		if a.Kind != kind || a.Color != "accent" || a.TTL != 0 {
			t.Fatalf("%s: annotation %+v", kind, a)
		}
		wantRect(t, a.Rect, 120, 120, 240, 120)
		if txt := resText(t, res); !strings.Contains(txt, "(id ann-1)") || !strings.Contains(txt, "clear_annotations") {
			t.Fatalf("%s: result %q", kind, txt)
		}
	}
}

func TestAnnotateDetailNamesColorAndLifetime(t *testing.T) {
	c := annDeps(t)
	p := c.prepare(t, "annotate", `{"kind":"arrow","x":10,"y":10,"x2":110,"y2":60,"color":"warn","ttl_seconds":5}`)
	if !strings.Contains(p.Step.Detail, "color warn, for 5s") {
		t.Fatalf("detail %q", p.Step.Detail)
	}
	p = c.prepare(t, "annotate", `{"kind":"label","x":10,"y":10,"text":"hi"}`)
	if !strings.Contains(p.Step.Detail, "color accent, until cleared") {
		t.Fatalf("detail %q", p.Step.Detail)
	}
}

func TestAnnotateBlankIDIsNotSuccess(t *testing.T) {
	c := annDeps(t)
	c.ann.blank = true // like core.NopOverlay: no surface took the annotation
	p := c.prepare(t, "annotate", `{"kind":"circle","x":10,"y":10,"width":50,"height":50}`)
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(resText(t, res), "unavailable") || strings.Contains(resText(t, res), "Drew") {
		t.Fatalf("result %+v", res)
	}
}

func TestAnnotateWithNopOverlay(t *testing.T) {
	d := newDeps(t)
	reg, err := New(Dependencies{Screen: ordScreen{d.scr, d.r}, Input: ordInput{d.in, d.r}, Windows: d.win})
	if err != nil {
		t.Fatal(err)
	}
	d.reg = reg
	d.shoot(t, "")
	p := d.prepare(t, "annotate", `{"kind":"label","x":1,"y":1,"text":"a"}`)
	res, err := p.Run(context.Background())
	if err != nil || !res.IsError {
		t.Fatalf("result %+v err %v: a drawing nobody shows must not count as success", res, err)
	}
}

func TestClearAnnotationsResetBeforeRun(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "clear_annotations", `{}`)
	c.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want a reset error")
	}
	if got := c.ann.Clears(); len(got) != 0 {
		t.Fatalf("cleared %q after a reset", got)
	}
}

func TestAnnotateArrow(t *testing.T) {
	c := annDeps(t)
	p := c.prepare(t, "annotate", `{"kind":"arrow","x":10,"y":10,"x2":110,"y2":60,"color":"warn","ttl_seconds":5}`)
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	a := c.ann.Annotations()[0]
	if a.Kind != core.AnnArrow || a.Color != "warn" || a.TTL != 5*time.Second {
		t.Fatalf("annotation %+v", a)
	}
	wantPoint(t, a.From, 12, 12)
	wantPoint(t, a.To, 132, 72)
	wantPoint(t, *p.Step.Target, 132, 72)
	if !strings.Contains(resText(t, res), "disappears after 5s") {
		t.Fatalf("result %q", resText(t, res))
	}
}

func TestAnnotateLabel(t *testing.T) {
	c := annDeps(t)
	c.run(t, "annotate", `{"kind":"label","x":50,"y":50,"text":"  Click here  ","color":"ok"}`)
	a := c.ann.Annotations()[0]
	if a.Kind != core.AnnLabel || a.Text != "Click here" || a.Color != "ok" {
		t.Fatalf("annotation %+v", a)
	}
	wantPoint(t, a.From, 60, 60)
}

func TestAnnotateBoxToTheEdge(t *testing.T) {
	c := annDeps(t)
	c.run(t, "annotate", `{"kind":"rect","x":0,"y":0,"width":1280,"height":800}`)
	wantRect(t, c.ann.Annotations()[0].Rect, 0, 0, 1536, 960)
}

func TestAnnotateRejectsBadArgs(t *testing.T) {
	c := annDeps(t)
	long := strings.Repeat("é", maxAnnotationText+1)
	for _, a := range []string{
		`{"kind":"star","x":1,"y":1,"width":2,"height":2}`, // unknown kind
		`{"x":1,"y":1,"width":2,"height":2}`,               // no kind
		`{"kind":"rect","x":1,"y":1,"height":2}`,           // missing width
		`{"kind":"rect","x":1,"y":1,"width":2}`,            // missing height
		`{"kind":"arrow","x":1,"y":1,"x2":5}`,              // missing y2
		`{"kind":"label","x":1,"y":1}`,                     // missing text
		`{"kind":"arrow","x":1,"y":1,"x2":5,"y2":5,"width":3}`,
		`{"kind":"label","x":1,"y":1,"text":"a","height":3}`,
		`{"kind":"circle","x":1,"y":1,"width":2,"height":2,"text":"a"}`,
		`{"kind":"circle","x":1,"y":1,"width":2,"height":2,"x2":3}`,
		`{"kind":"rect","x":1,"y":1,"width":0,"height":2}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":-2}`,
		`{"kind":"rect","x":1000,"y":10,"width":300,"height":2}`, // reaches past the right edge
		`{"kind":"rect","x":10,"y":700,"width":20,"height":101}`, // reaches past the bottom edge
		`{"kind":"rect","x":-1,"y":1,"width":2,"height":2}`,
		`{"kind":"rect","x":1280,"y":1,"width":2,"height":2}`,
		`{"kind":"arrow","x":1,"y":1,"x2":1280,"y2":5}`,
		`{"kind":"arrow","x":1,"y":1,"x2":5,"y2":-1}`,
		`{"kind":"label","x":1,"y":800,"text":"a"}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":2,"color":"red"}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":2,"ttl_seconds":301}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":2,"ttl_seconds":-1}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":2,"ttl_seconds":1.5}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":2,"output":"NOPE-1"}`,
		`{"kind":"label","x":1,"y":1,"text":""}`,
		`{"kind":"label","x":1,"y":1,"text":"   "}`,
		`{"kind":"label","x":1,"y":1,"text":"two\nlines"}`,
		fmt.Sprintf(`{"kind":"label","x":1,"y":1,"text":%q}`, long),
		`{"kind":"rect","x":"1","y":1,"width":2,"height":2}`,
		`{"kind":"rect","x":1,"y":1,"width":2,"height":2,"bogus":true}`,
	} {
		_, err := c.reg.Prepare(context.Background(), "annotate", []byte(a))
		if err == nil {
			t.Fatalf("Prepare %s: want an error", a)
		}
	}
	if n := len(c.ann.Annotations()); n != 0 {
		t.Fatalf("%d annotations drawn for refused calls", n)
	}
}

func TestAnnotateLimitsAccepted(t *testing.T) {
	c := annDeps(t)
	c.prepare(t, "annotate", `{"kind":"rect","x":1,"y":1,"width":2,"height":2,"ttl_seconds":300}`)
	c.prepare(t, "annotate", `{"kind":"rect","x":1,"y":1,"width":2,"height":2,"ttl_seconds":0}`)
	c.prepare(t, "annotate", fmt.Sprintf(`{"kind":"label","x":1,"y":1,"text":%q}`, strings.Repeat("é", maxAnnotationText)))
}

func TestAnnotateNeedsScreenshot(t *testing.T) {
	c := newConvDeps(t)
	_, err := c.reg.Prepare(context.Background(), "annotate", []byte(`{"kind":"label","x":1,"y":1,"text":"a"}`))
	if err == nil || !strings.Contains(err.Error(), "screenshot") {
		t.Fatalf("err %v", err)
	}
}

func TestAnnotateHonorsOverlayOptOut(t *testing.T) {
	c := annDeps(t)
	c.overlay = false
	p := c.prepare(t, "annotate", `{"kind":"circle","x":10,"y":10,"width":50,"height":50}`)
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n := len(c.ann.Annotations()); n != 0 {
		t.Fatalf("%d annotations drawn with the overlay off", n)
	}
	if res.IsError || !strings.Contains(resText(t, res), "turned off") {
		t.Fatalf("result %+v", res)
	}
	// Turning it back on is honored at Run time, not frozen at Prepare.
	c.overlay = true
	if _, err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(c.ann.Annotations()); n != 1 {
		t.Fatalf("%d annotations after enabling the overlay", n)
	}
}

func TestAnnotateStaleGroundingDrawsNothing(t *testing.T) {
	c := annDeps(t)
	p := c.prepare(t, "annotate", `{"kind":"rect","x":1,"y":1,"width":20,"height":20}`)
	c.shoot(t, "") // a newer screenshot supersedes the one the call was grounded in
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want an error for a superseded screenshot")
	}
	p = c.prepare(t, "annotate", `{"kind":"rect","x":1,"y":1,"width":20,"height":20}`)
	c.reg.Reset()
	if _, err := p.Run(context.Background()); err == nil {
		t.Fatal("want an error after a reset")
	}
	if n := len(c.ann.Annotations()); n != 0 {
		t.Fatalf("%d annotations drawn from stale grounding", n)
	}
}

func TestAnnotatePreCanceled(t *testing.T) {
	c := annDeps(t)
	p := c.prepare(t, "annotate", `{"kind":"rect","x":1,"y":1,"width":20,"height":20}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Run(ctx); err == nil {
		t.Fatal("want a cancellation error")
	}
	if n := len(c.ann.Annotations()); n != 0 {
		t.Fatalf("%d annotations drawn after cancel", n)
	}
}

func TestClearAnnotations(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "clear_annotations", `{}`)
	if got := c.ann.Clears(); len(got) != 0 {
		t.Fatalf("Prepare cleared %v", got)
	}
	if p.Mutates || !p.RequiresTakeover || p.MandatoryApproval || p.Consequential {
		t.Fatalf("flags %+v", p)
	}
	if p.Step.Detail != "clear all annotations" {
		t.Fatalf("detail %q", p.Step.Detail)
	}
	res, err := p.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if resText(t, res) != "Cleared all annotations." {
		t.Fatalf("result %q", resText(t, res))
	}
	res = c.run(t, "clear_annotations", `{"id":"ann-7"}`)
	if resText(t, res) != "Cleared annotation ann-7." {
		t.Fatalf("result %q", resText(t, res))
	}
	// Clearing is always allowed, even with the overlay off.
	c.overlay = false
	c.run(t, "clear_annotations", `{}`)
	got := c.ann.Clears()
	if len(got) != 3 || got[0] != "" || got[1] != "ann-7" || got[2] != "" {
		t.Fatalf("clears %q", got)
	}
	c.prepareErr(t, "clear_annotations", `{"id":5}`)
	c.prepareErr(t, "clear_annotations", `{"all":true}`)
}

func TestClearAnnotationsPreCanceled(t *testing.T) {
	c := newConvDeps(t)
	p := c.prepare(t, "clear_annotations", `{}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Run(ctx); err == nil {
		t.Fatal("want a cancellation error")
	}
	if got := c.ann.Clears(); len(got) != 0 {
		t.Fatalf("cleared %q after cancel", got)
	}
}
