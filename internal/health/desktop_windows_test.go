package health

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Desktop checks run against fake capability probes only: no input is sent and no pixel read.

func runDesktop(t *testing.T, ctx context.Context, caps func(context.Context) (error, error)) (Result, Result) {
	t.Helper()
	rep := (&Checker{Probes: []Probe{DesktopProbe(DesktopOptions{Capabilities: caps})}}).Run(ctx)
	i, ok1 := rep.Result(Input)
	c, ok2 := rep.Result(Capture)
	if !ok1 || !ok2 {
		t.Fatalf("missing results: %+v", rep)
	}
	return i, c
}

// waylandWords never belong in a Windows desktop result.
var waylandWords = []string{"Wayland", "compositor", "niri", "sway", "screencopy", "WAYLAND_DISPLAY", "at-spi"}

func noWaylandWords(t *testing.T, rs ...Result) {
	t.Helper()
	for _, r := range rs {
		for _, w := range waylandWords {
			if strings.Contains(r.Summary+r.Fix, w) {
				t.Fatalf("%q in Windows result %+v", w, r)
			}
		}
	}
}

func TestDesktopAvailable(t *testing.T) {
	i, c := runDesktop(t, context.Background(), func(context.Context) (error, error) { return nil, nil })
	if i.Status != OK || c.Status != OK || !i.Required || !c.Required {
		t.Fatalf("%+v %+v", i, c)
	}
	if i.Title() != "Virtual input" || c.Title() != "Screen capture" {
		t.Fatalf("titles %q %q", i.Title(), c.Title())
	}
	noWaylandWords(t, i, c)
}

// A service session or a locked workstation fails both checks, each with its own fix, and the
// failures are required: fazai can't work without them.
func TestDesktopUnavailableSession(t *testing.T) {
	in := errors.New("win32: fazai runs in session 0 (a service), which has no interactive desktop")
	cp := errors.New("win32: BitBlt: Access is denied.")
	i, c := runDesktop(t, context.Background(), func(context.Context) (error, error) { return in, cp })
	if i.Status != Failed || !i.Required || !strings.Contains(i.Fix, "not as a service") || i.Detail != in.Error() {
		t.Fatalf("input %+v", i)
	}
	if c.Status != Failed || !c.Required || !strings.Contains(c.Fix, "Unlock the session") || c.Detail != cp.Error() {
		t.Fatalf("capture %+v", c)
	}
	if rep := (Report{Results: []Result{i, c}}); rep.Healthy() {
		t.Fatal("desktop failures must make the report unhealthy")
	}
	noWaylandWords(t, i, c)
}

func TestDesktopInputOnlyFails(t *testing.T) {
	in := errors.New(`win32: the input desktop is "Winlogon", fazai runs on "Default" (a secure desktop or a locked session)`)
	i, c := runDesktop(t, context.Background(), func(context.Context) (error, error) { return in, nil })
	if i.Status != Failed || c.Status != OK {
		t.Fatalf("%+v %+v", i, c)
	}
}

// nil Capabilities fails closed: the probe never picks a native check on its own.
func TestDesktopNilCapabilitiesFailsClosed(t *testing.T) {
	i, c := runDesktop(t, context.Background(), nil)
	for _, r := range []Result{i, c} {
		if r.Status != Failed || !r.Required || !strings.Contains(r.Summary, "can't be checked") {
			t.Fatalf("%+v", r)
		}
	}
}

// A probe that ends at its deadline fails with a timeout, and a late success is not trusted.
func TestDesktopCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	i, c := runDesktop(t, ctx, func(ctx context.Context) (error, error) {
		<-ctx.Done()
		return ctx.Err(), ctx.Err()
	})
	for _, r := range []Result{i, c} {
		if r.Status != Failed || !strings.Contains(r.Summary, "in time") {
			t.Fatalf("%+v", r)
		}
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	i, c = runDesktop(t, ctx2, func(context.Context) (error, error) {
		cancel2()
		return nil, nil
	})
	if i.Status != Failed || c.Status != Failed {
		t.Fatalf("late OK trusted: %+v %+v", i, c)
	}
}

func TestUIAutomationProbe(t *testing.T) {
	run := func(ctx context.Context, dial func(context.Context) error) Result {
		r, _ := (&Checker{Probes: []Probe{A11yProbe(dial)}}).Run(ctx).Result(A11y)
		return r
	}
	if r := run(context.Background(), nil); r.Status != Skipped || r.Required || r.Title() != "UI Automation" {
		t.Fatalf("nil dial: %+v", r)
	}
	if r := run(context.Background(), func(context.Context) error { return nil }); r.Status != OK || r.Summary != "UI Automation reachable" {
		t.Fatalf("ok: %+v", r)
	}
	r := run(context.Background(), func(context.Context) error { return errors.New("CoCreateInstance: class not registered") })
	if r.Status != Failed || r.Required || !strings.Contains(r.Fix, "screenshots") || strings.Contains(r.Fix, "at-spi") {
		t.Fatalf("err: %+v", r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	r = run(ctx, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	if r.Status != Failed || r.Summary != "UI Automation didn't answer in time" {
		t.Fatalf("timeout: %+v", r)
	}
}
