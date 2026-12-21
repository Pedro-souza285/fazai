package tools

import (
	"context"
	"errors"
	"time"
)

// In-process calls into the OS that cannot be interrupted (ShellExecute, the Win32 clipboard).
// Pure Go: tested on every platform; only Windows uses it today.

const (
	// cancelGrace is how long a canceled tool still waits for its in-process call, so it can say
	// whether the call happened. Every call here checks ctx and returns quickly when it can.
	cancelGrace = 250 * time.Millisecond
	// maxWinCalls bounds in-process calls running at once, abandoned ones included: a call that
	// hangs in the OS keeps its slot until it returns, so repeated retries cannot pile up goroutines
	// and OS threads.
	maxWinCalls = 4
)

var winCallSlots = make(chan struct{}, maxWinCalls)

// errWinBusy: every slot is held by an earlier call that has not returned; nothing was started.
var errWinBusy = errors.New("earlier calls to Windows have not finished yet; nothing was started, try again shortly")

// callOutcome is how an in-process call ended for the caller.
type callOutcome[T any] struct {
	val T
	err error // fn's own error, when returned
	// returned reports fn returned and val/err are its result. When false, fn either never ran
	// (stop is errWinBusy) or was abandoned still running (stop is ctx.Err() or a timeout).
	returned bool
	// stop is why the caller stopped waiting early: nil when fn returned in time.
	stop error
}

type callResult[T any] struct {
	val T
	err error
}

// inProcess runs fn, an in-process Win32 call that may block in the OS, on its own goroutine and
// waits for it until timeout. When ctx ends it waits cancelGrace more so the caller can report
// whether fn acted. fn gets a context that ends when ctx does and, at the latest, when inProcess
// returns: fn must check it before any effect it can still avoid, so a call abandoned on timeout
// or cancel never starts one afterwards. A ctx that has ended wins over a timeout in stop.
func inProcess[T any](ctx context.Context, timeout time.Duration, fn func(context.Context) (T, error)) callOutcome[T] {
	if err := ctx.Err(); err != nil {
		return callOutcome[T]{stop: err}
	}
	select {
	case winCallSlots <- struct{}{}:
	default:
		return callOutcome[T]{stop: errWinBusy}
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()                      // whatever happens, fn's context ends when the caller stops waiting
	done := make(chan callResult[T], 1) // buffered: an abandoned fn must not block on send
	go func() {
		defer func() { <-winCallSlots }()
		v, err := fn(cctx)
		done <- callResult[T]{v, err}
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-done:
		// ctx may have ended as fn returned: report it, so a cancel is never lost.
		return callOutcome[T]{val: r.val, err: r.err, returned: true, stop: ctx.Err()}
	case <-t.C:
		if err := ctx.Err(); err != nil {
			return callOutcome[T]{stop: err}
		}
		return callOutcome[T]{stop: errTimedOut}
	case <-ctx.Done():
	}
	g := time.NewTimer(cancelGrace)
	defer g.Stop()
	select {
	case r := <-done:
		return callOutcome[T]{val: r.val, err: r.err, returned: true, stop: ctx.Err()}
	case <-g.C:
		return callOutcome[T]{stop: ctx.Err()}
	}
}

var errTimedOut = errors.New("timed out")
