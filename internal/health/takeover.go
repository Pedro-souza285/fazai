package health

import (
	"context"
	"errors"
	"strings"
	"sync"

	"github.com/nathabonfim59/fazai/internal/takeover"
)

// Watcher is the physical-input watcher (takeover.Runner in production).
type Watcher interface {
	Run(ctx context.Context, emit func(takeover.Event), report func(takeover.Health)) error
}

// TakeoverProbe starts w, waits for its first health report, cancels it and waits for it to stop.
// The watcher does read the input devices, as it always does; its events are discarded here, never
// recorded or logged. A nil w fails the check. It is for
// `fazai doctor`; the daemon already runs a watcher and reports its health live, so it passes no
// takeover probe and keeps the live text through Report.Merge.
//
// w.Run must return once its context is cancelled, having closed what it opened.
func TakeoverProbe(w Watcher, required bool) Probe {
	return Probe{Checks: []Check{Takeover}, Run: func(ctx context.Context) []Result {
		return []Result{checkTakeover(ctx, w, required)}
	}}
}

func checkTakeover(ctx context.Context, w Watcher, required bool) Result {
	res := func(status Status, summary, fix, detail string) Result {
		return Result{Check: Takeover, Required: required, Status: status, Summary: summary, Fix: fix, Detail: detail}
	}
	if w == nil {
		return res(Failed, "Takeover detection can't be checked", "", "no watcher is configured")
	}
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		once  sync.Once
		first takeover.Health
		got   = make(chan struct{})
	)
	report := func(h takeover.Health) {
		once.Do(func() {
			first = h
			close(got)
			cancel() // one report is the answer; stop watching
		})
	}
	err := w.Run(wctx, func(takeover.Event) {}, report)

	select {
	case <-got:
	default:
		if ctx.Err() != nil {
			return res(Failed, "Takeover detection didn't start in time", "", ctx.Err().Error())
		}
		detail := "stopped before it reported"
		if err != nil {
			detail = err.Error()
		}
		return res(Failed, "Takeover detection didn't start", "", detail)
	}

	if first.OK() {
		// Cancelling is how the probe stops the watcher, so a context error is the expected way
		// out; anything else means it did not shut down cleanly.
		if err != nil && !errors.Is(err, context.Canceled) {
			return res(Failed, "Takeover detection didn't stop cleanly", "", err.Error())
		}
		return res(OK, "Keyboard and mouse can be watched", "", "")
	}
	permission := errors.Is(err, takeover.ErrPermission) || strings.Contains(strings.ToLower(first.Fault), "permission denied")
	switch {
	case permission:
		return res(Failed, "Can't read the keyboard and mouse",
			"Add your user to the input group (sudo usermod -aG input $USER), then log out and back in.", first.Fault)
	case errors.Is(err, takeover.ErrNoDevices):
		return res(Failed, "No physical keyboard and mouse found to watch",
			"Connect a keyboard and mouse. Takeover detection can be turned off in Settings.", first.Fault)
	}
	detail := first.Fault
	if detail == "" && err != nil {
		detail = err.Error()
	}
	return res(Failed, "Takeover detection isn't working", "", detail)
}
