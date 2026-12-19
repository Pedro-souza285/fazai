package capture

import "context"

// PointerHandler is one surface's pass-through participant. The coordinator
// invokes it on the UI main thread: ignore asks for an empty input region,
// !ignore restores the surface's normal region. The participant must call
// done exactly once when the change is confirmed by the compositor, or with
// the failure reason. done is safe to call from any goroutine, late, and
// after the surface is torn down. A participant with no mapped surface may
// complete immediately; a surface that maps or remaps must consult
// PointerSuppressed so no presented frame is clickable.
type PointerHandler func(ignore bool, done func(error))

// SetPointerHandler registers, replaces or removes (nil) the surface's
// pass-through participant. It runs on the UI main thread; removal is
// idempotent. When suppression is already in effect a fresh handler is
// invoked with the current intent as soon as it is set.
func (s *Surface) SetPointerHandler(h PointerHandler) error {
	// API sketch for phase 2 M1b: the coordinator wires this when the
	// pointer suppression fix lands.
	return nil
}

// PointerSuppressed reports the coordinator's current pass-through intent:
// true while any PassThrough holds suppression. A surface that maps or
// remaps reads it to come up already-suppressed.
func (s *Surface) PointerSuppressed() bool {
	// API sketch for phase 2 M1b.
	return false
}

// PassThrough empties the input region of every registered participant,
// waits for all of them to acknowledge, runs fn on the calling goroutine
// with no coordinator lock held, and restores regions when the last caller
// releases. The restore pass reaches every participant that was pushed,
// even one whose confirmation failed, since its region may have been
// applied before the failure was reported. Concurrent and nested calls
// share one suppression session. PassThrough returns the acquisition or
// restoration failure, ctx.Err on cancellation, or ErrShutdown on or after
// Close. Suppression is independent of the visibility suppression done by
// HideForCapture and needs no compositor roundtrip: every changed mapped
// surface acknowledges individually.
func (c *Coordinator) PassThrough(ctx context.Context, fn func() error) error {
	// API sketch for phase 2 M1b: real suppression lands with the fix.
	if err := ctx.Err(); err != nil {
		return err
	}
	if fn != nil {
		return fn()
	}
	return nil
}
