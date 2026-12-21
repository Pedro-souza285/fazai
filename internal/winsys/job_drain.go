package winsys

import (
	"errors"
	"fmt"
	"time"
)

const (
	// jobDrainLimit bounds how long Drain waits to see a job empty. TerminateJobObject only
	// starts ending the processes in a job; they are gone a little later.
	jobDrainLimit = 2 * time.Second
	// jobDrainPoll is how often the job's process count is read meanwhile.
	jobDrainPoll = 10 * time.Millisecond
)

// ErrJobNotDrained means a job still counted running processes when Drain gave up.
var ErrJobNotDrained = errors.New("the job did not empty after termination")

// drainJob waits, at most limit, to observe active() report no running process. The first
// nonzero count ends what is left once through terminate; later counts are only polled.
// drained reports whether zero was observed. err keeps a failed terminate even when zero was
// observed afterwards, a query failure (drained false at once) and a timeout (drained false,
// ErrJobNotDrained), joined. active is never called after drainJob returns.
func drainJob(active func() (uint32, error), terminate func() error, limit, interval time.Duration) (drained bool, err error) {
	deadline := time.Now().Add(limit)
	var termErr error
	terminated := false
	for {
		n, qerr := active()
		if qerr != nil {
			return false, errors.Join(termErr, fmt.Errorf("count job processes: %w", qerr))
		}
		if n == 0 {
			return true, termErr
		}
		if !terminated {
			terminated = true
			if terr := terminate(); terr != nil {
				termErr = fmt.Errorf("terminate job: %w", terr)
			}
		}
		left := time.Until(deadline)
		if left <= 0 {
			return false, errors.Join(termErr, fmt.Errorf("%w: %d still running after %v", ErrJobNotDrained, n, limit))
		}
		time.Sleep(min(interval, left))
	}
}
