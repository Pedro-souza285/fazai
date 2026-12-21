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
	// jobDrainPoll is how often the job is observed meanwhile.
	jobDrainPoll = 10 * time.Millisecond
)

// ErrJobNotDrained means Drain did not see every process of a job exit: some were still there
// when it gave up, or it could not tell. Every Drain that returns drained false returns it, joined
// with the cause if there is one.
var ErrJobNotDrained = errors.New("the job did not empty after termination")

// jobState is one observation of a job.
type jobState struct {
	active  uint32 // processes the job still counts
	exiting int    // processes seen in the job whose handles are not signaled yet
	fresh   bool   // a running process was seen for the first time
}

// drainJob waits, at most limit, to observe a job with no process counted and none exiting. The
// first nonzero count ends what is left through terminate, and so does a later one that comes
// with a process not seen before: it may have been started after the last termination. Otherwise
// the job is only polled.
//
// drained reports whether the empty job was observed. err keeps failed terminations even when it
// was, an observation failure (drained false at once, after one termination if there was none
// yet) and a timeout (drained false, ErrJobNotDrained), joined. observe is never called after
// drainJob returns.
func drainJob(observe func() (jobState, error), terminate func() error, limit, interval time.Duration) (drained bool, err error) {
	deadline := time.Now().Add(limit)
	var termErr error
	terminated := false
	end := func() {
		terminated = true
		// The first failure is kept: repeats would only say the same again.
		if terr := terminate(); terr != nil && termErr == nil {
			termErr = fmt.Errorf("terminate job: %w", terr)
		}
	}
	for {
		s, oerr := observe()
		if oerr != nil {
			if !terminated {
				end()
			}
			return false, errors.Join(termErr, fmt.Errorf("observe job: %w", oerr))
		}
		if s.active == 0 && s.exiting == 0 {
			return true, termErr
		}
		if s.active > 0 && (!terminated || s.fresh) {
			end()
		}
		left := time.Until(deadline)
		if left <= 0 {
			return false, errors.Join(termErr, fmt.Errorf("%w: %d still running and %d not fully exited after %v",
				ErrJobNotDrained, s.active, s.exiting, limit))
		}
		time.Sleep(min(interval, left))
	}
}
