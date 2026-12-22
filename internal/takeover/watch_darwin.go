package takeover

import (
	"context"
	"errors"
)

// ErrUnsupported means this build has no way to see the user's own input.
var ErrUnsupported = errors.New("takeover: watching the keyboard and mouse isn't supported on macOS yet")

// Runner has nothing to watch with yet. It reports that and fails, so whatever needs a healthy
// watcher before it acts does not act.
type Runner struct{}

// New returns the macOS watcher, which never becomes healthy.
func New() *Runner { return &Runner{} }

// Run reports the fault once and returns it.
func (*Runner) Run(ctx context.Context, _ func(Event), report func(Health)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	report(Health{Fault: ErrUnsupported.Error()})
	return ErrUnsupported
}
