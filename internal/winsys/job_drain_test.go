package winsys

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// fakeJob scripts the process counts a job reports, one per query; past the script it repeats
// the last count. exiting and fresh, where set, script the rest of the same observations. err,
// when set, is returned by the query at index errAt.
type fakeJob struct {
	counts     []uint32
	exiting    []int
	fresh      []bool
	err        error
	errAt      int
	queries    int
	terminates int
	termErr    error
	queryTimes []time.Time
}

func (f *fakeJob) observe() (jobState, error) {
	i := f.queries
	f.queries++
	f.queryTimes = append(f.queryTimes, time.Now())
	if f.err != nil && i == f.errAt {
		return jobState{}, f.err
	}
	if i >= len(f.counts) {
		i = len(f.counts) - 1
	}
	s := jobState{active: f.counts[i]}
	if i < len(f.exiting) {
		s.exiting = f.exiting[i]
	}
	if i < len(f.fresh) {
		s.fresh = f.fresh[i]
	}
	return s, nil
}

func (f *fakeJob) terminate() error {
	f.terminates++
	return f.termErr
}

func TestDrainJobEmptyAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeJob{counts: []uint32{0}}
		start := time.Now()
		drained, err := drainJob(f.observe, f.terminate, time.Second, 10*time.Millisecond)
		if !drained || err != nil {
			t.Fatalf("drainJob = %v, %v; want drained", drained, err)
		}
		if f.queries != 1 || f.terminates != 0 || time.Since(start) != 0 {
			t.Fatalf("queries %d, terminates %d, waited %v; want 1, 0, none", f.queries, f.terminates, time.Since(start))
		}
	})
}

func TestDrainJobDelayedZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Terminating a job is asynchronous: the count falls over a few polls.
		f := &fakeJob{counts: []uint32{3, 2, 1, 0}}
		start := time.Now()
		drained, err := drainJob(f.observe, f.terminate, time.Second, 10*time.Millisecond)
		if !drained || err != nil {
			t.Fatalf("drainJob = %v, %v; want drained", drained, err)
		}
		if f.queries != 4 {
			t.Fatalf("queries = %d, want 4 (none after zero)", f.queries)
		}
		if f.terminates != 1 {
			t.Fatalf("terminates = %d, want exactly one, on the first nonzero count", f.terminates)
		}
		if got := time.Since(start); got != 30*time.Millisecond {
			t.Fatalf("waited %v, want three polls of 10ms", got)
		}
	})
}

func TestDrainJobTerminateErrorWithObservedZero(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		termErr := errors.New("terminate refused")
		f := &fakeJob{counts: []uint32{1, 0}, termErr: termErr}
		drained, err := drainJob(f.observe, f.terminate, time.Second, 10*time.Millisecond)
		if !drained {
			t.Fatal("zero was observed but drained is false")
		}
		if !errors.Is(err, termErr) {
			t.Fatalf("err = %v, want the terminate error kept", err)
		}
	})
}

func TestDrainJobQueryErrorIsNotDrained(t *testing.T) {
	queryErr := errors.New("query refused")
	for _, tc := range []struct {
		name   string
		counts []uint32
		errAt  int
		terms  int
	}{
		{"first query", []uint32{1}, 0, 1},
		{"after a nonzero count", []uint32{2, 1}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fakeJob{counts: tc.counts, err: queryErr, errAt: tc.errAt}
				drained, err := drainJob(f.observe, f.terminate, time.Second, 10*time.Millisecond)
				if drained || !errors.Is(err, queryErr) {
					t.Fatalf("drainJob = %v, %v; want not drained with the query error", drained, err)
				}
				if f.queries != tc.errAt+1 || f.terminates != tc.terms {
					t.Fatalf("queries %d, terminates %d; want %d, %d", f.queries, f.terminates, tc.errAt+1, tc.terms)
				}
			})
		})
	}
}

func TestDrainJobTimeoutIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeJob{counts: []uint32{1}}
		const limit, poll = 95 * time.Millisecond, 10 * time.Millisecond
		start := time.Now()
		drained, err := drainJob(f.observe, f.terminate, limit, poll)
		if drained || !errors.Is(err, ErrJobNotDrained) {
			t.Fatalf("drainJob = %v, %v; want not drained, ErrJobNotDrained", drained, err)
		}
		// The last sleep is clipped to the deadline: exactly the limit, never past it.
		if got := time.Since(start); got != limit {
			t.Fatalf("waited %v, want exactly %v", got, limit)
		}
		if f.terminates != 1 {
			t.Fatalf("terminates = %d, want exactly one", f.terminates)
		}
		// No query after drainJob returned: the caller closes the job right away.
		queries := f.queries
		time.Sleep(time.Second)
		synctest.Wait()
		if f.queries != queries {
			t.Fatalf("queried %d more times after returning", f.queries-queries)
		}
		if last := f.queryTimes[len(f.queryTimes)-1]; last.Sub(start) != limit {
			t.Fatalf("last query at %v, want at the deadline %v", last.Sub(start), limit)
		}
	})
}

// The native failure this guards against: the job counts nobody, but a process it held has not
// let go of its files yet.
func TestDrainJobWaitsForExitingProcesses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeJob{counts: []uint32{1, 0, 0, 0}, exiting: []int{1, 1, 1, 0}, fresh: []bool{true}}
		drained, err := drainJob(f.observe, f.terminate, time.Second, 10*time.Millisecond)
		if !drained || err != nil {
			t.Fatalf("drainJob = %v, %v; want drained", drained, err)
		}
		if f.queries != 4 || f.terminates != 1 {
			t.Fatalf("queries %d, terminates %d; want 4, 1", f.queries, f.terminates)
		}
	})
}

func TestDrainJobExitingProcessTimesOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeJob{counts: []uint32{0, 0, 0}, exiting: []int{1, 1, 1}}
		const limit = 20 * time.Millisecond
		start := time.Now()
		drained, err := drainJob(f.observe, f.terminate, limit, 10*time.Millisecond)
		if drained || !errors.Is(err, ErrJobNotDrained) {
			t.Fatalf("drainJob = %v, %v; want not drained, ErrJobNotDrained", drained, err)
		}
		if got := time.Since(start); got != limit {
			t.Fatalf("waited %v, want %v", got, limit)
		}
		if f.terminates != 0 {
			t.Fatalf("terminated %d times with nothing left running", f.terminates)
		}
	})
}

func TestDrainJobTerminatesAgainForNewProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeJob{counts: []uint32{1, 1, 1, 0}, fresh: []bool{true, false, true, false}}
		drained, err := drainJob(f.observe, f.terminate, time.Second, 10*time.Millisecond)
		if !drained || err != nil {
			t.Fatalf("drainJob = %v, %v; want drained", drained, err)
		}
		if f.terminates != 2 {
			t.Fatalf("terminates = %d, want one at first and one for the new process", f.terminates)
		}
	})
}
