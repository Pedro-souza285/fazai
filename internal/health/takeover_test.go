package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

type fakeWatcher struct {
	run     func(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error
	stopped atomic.Bool
}

func (f *fakeWatcher) Run(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error {
	defer f.stopped.Store(true)
	return f.run(ctx, emit, report)
}

func healthyHealth() takeover.Health {
	return takeover.Health{Alive: true, Keyboard: true, Pointer: true}
}

func TestTakeoverFirstReportThenStopsAndWaits(t *testing.T) {
	w := &fakeWatcher{run: func(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error {
		emit(takeover.Event{Kind: takeover.Key}) // dropped, never inspected
		report(healthyHealth())
		<-ctx.Done() // keeps running until the probe cancels it
		return ctx.Err()
	}}
	r := checkTakeover(context.Background(), w, true)
	if r.Status != OK || !r.Required {
		t.Fatalf("%+v", r)
	}
	if !w.stopped.Load() {
		t.Fatal("probe returned before the watcher stopped")
	}
}

func TestTakeoverPermissionDenied(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		fault := "takeover: permission denied reading /dev/input (add your user to the 'input' group and log in again)"
		report(takeover.Health{Alive: true, Fault: fault})
		return fmt.Errorf("%w: %s", takeover.ErrPermission, fault)
	}}
	r := checkTakeover(context.Background(), w, true)
	if r.Status != Failed || !strings.Contains(r.Fix, "input group") || !strings.Contains(r.Fix, "log out") {
		t.Fatalf("%+v", r)
	}
}

func TestTakeoverPermissionRecognizedFromFaultAlone(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(takeover.Health{Fault: "takeover: Permission denied reading /dev/input"})
		return errors.New("stopped")
	}}
	if r := checkTakeover(context.Background(), w, true); !strings.Contains(r.Fix, "input group") {
		t.Fatalf("%+v", r)
	}
}

func TestTakeoverNoDevices(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(takeover.Health{Alive: true, Fault: "takeover: no readable keyboard and pointing device"})
		return fmt.Errorf("%w: x", takeover.ErrNoDevices)
	}}
	r := checkTakeover(context.Background(), w, true)
	if r.Status != Failed || !strings.Contains(r.Summary, "No physical keyboard") {
		t.Fatalf("%+v", r)
	}
}

func TestTakeoverNilWatcherFailsClearly(t *testing.T) {
	r := checkTakeover(context.Background(), nil, true)
	if r.Status != Failed || !r.Required || !strings.Contains(r.Summary, "can't be checked") {
		t.Fatalf("%+v", r)
	}
	rep := (&Checker{Probes: []Probe{TakeoverProbe(nil, true)}}).Run(context.Background())
	if rep.Healthy() {
		t.Fatal("a missing watcher must not read as healthy")
	}
}

// Healthy first report, then Run ends with something other than the probe's own cancellation.
func TestTakeoverHealthyButUncleanStopIsReported(t *testing.T) {
	w := &fakeWatcher{run: func(ctx context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(healthyHealth())
		<-ctx.Done()
		return errors.New("close /dev/input/event3: bad file descriptor")
	}}
	r := checkTakeover(context.Background(), w, true)
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't stop cleanly") || !strings.Contains(r.Detail, "bad file descriptor") {
		t.Fatalf("%+v", r)
	}
}

func TestTakeoverStopsWithoutReporting(t *testing.T) {
	w := &fakeWatcher{run: func(context.Context, func(takeover.Event), func(takeover.Health)) error {
		return errors.New("boom")
	}}
	r := checkTakeover(context.Background(), w, true)
	if r.Status != Failed || r.Detail != "boom" {
		t.Fatalf("%+v", r)
	}
}

func TestTakeoverDeadlineWithoutReport(t *testing.T) {
	w := &fakeWatcher{run: func(ctx context.Context, _ func(takeover.Event), _ func(takeover.Health)) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	r := checkTakeover(ctx, w, true)
	if r.Status != Failed || !strings.Contains(r.Summary, "in time") || !w.stopped.Load() {
		t.Fatalf("%+v stopped=%v", r, w.stopped.Load())
	}
}

func TestTakeoverOptionalWhenNotRequired(t *testing.T) {
	w := &fakeWatcher{run: func(_ context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(takeover.Health{Fault: "takeover: no readable keyboard and pointing device"})
		return takeover.ErrNoDevices
	}}
	rep := (&Checker{Probes: []Probe{TakeoverProbe(w, false)}}).Run(context.Background())
	if r, _ := rep.Result(Takeover); r.Status != Failed || r.Required {
		t.Fatalf("%+v", r)
	}
	if !rep.Healthy() {
		t.Fatal("an optional takeover failure must not make the report unhealthy")
	}
}

func TestTakeoverRunnerFirstReportIsTheAnswerEvenIfLaterOnesDiffer(t *testing.T) {
	w := &fakeWatcher{run: func(ctx context.Context, _ func(takeover.Event), report func(takeover.Health)) error {
		report(healthyHealth())
		report(takeover.Health{Fault: "later fault"}) // after cancel; must not change the answer
		<-ctx.Done()
		return ctx.Err()
	}}
	if r := checkTakeover(context.Background(), w, true); r.Status != OK {
		t.Fatalf("%+v", r)
	}
}
