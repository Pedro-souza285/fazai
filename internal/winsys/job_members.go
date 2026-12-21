package winsys

import (
	"errors"
	"fmt"
	"math"
)

const (
	// maxJobMembers bounds both the process ids read from one job and the handles held for it.
	maxJobMembers = 4096
	// jobListStart is how many process ids the first query of a job leaves room for.
	jobListStart = 64
	// jobListTries bounds how often a capture lists again because processes joined meanwhile.
	jobListTries = 3
	// maxMemberErrors bounds the distinct errors kept per job; the rest are only counted.
	maxMemberErrors = 8
)

var (
	// errProcessGone is returned by memberOps.open for an id that names no process object any
	// more: it is fully torn down, so there is nothing left to wait for.
	errProcessGone = errors.New("no such process")
	// errTooManyMembers means a job had more processes than fazai tracks.
	errTooManyMembers = fmt.Errorf("the job holds more than %d processes", maxJobMembers)
	// errJobGrowing means processes kept joining a job through every listing of one capture.
	errJobGrowing = errors.New("processes kept joining the job while it was listed")
)

// memberOps are the system calls behind jobMembers.
type memberOps struct {
	// total counts every process that ever joined the job.
	total func() (uint32, error)
	// list returns the ids of the processes in the job. It may return some along with an error.
	list func() ([]uint32, error)
	// open returns a handle that can be waited on, or errProcessGone.
	open func(pid uint32) (uintptr, error)
	// member reports whether the process behind a handle belongs to the job.
	member func(h uintptr) (bool, error)
	// exited reports, without waiting, whether the process behind a handle has exited.
	exited func(h uintptr) (bool, error)
	close  func(h uintptr) error
}

// jobMembers holds a verified handle to each process seen in a job until that process has
// exited. A job stops counting a process before the process object is signaled, and until then
// it may still have files and its working directory open, so a count of zero proves too little.
//
// A held handle keeps its process id from being reused, so ids are safe keys. jobMembers is not
// safe for concurrent use: Job guards it with its mutex.
type jobMembers struct {
	ops  memberOps
	held map[uint32]uintptr

	// missed are failures that may have left a process untracked: with any of them the job can
	// no longer be reported as drained. closing are failed handle closes, which prove nothing
	// about the processes.
	missed, closing errorSet
}

func newJobMembers(ops memberOps) jobMembers {
	return jobMembers{ops: ops, held: make(map[uint32]uintptr)}
}

// capture takes a handle to every process in the job that has none yet and reports whether it
// found one still running. It lists again, a few times at most, when processes joined during
// the listing; if they still do on the last try, one may have gone unseen and that is a failure.
// Failures are kept in missed, never returned, so they cannot stop a termination.
//
// What it cannot see is a process that both joined and left the job between two captures, or
// one that exited by itself before the first: neither is listed, so no handle to it exists.
func (m *jobMembers) capture() (fresh bool) {
	for range jobListTries {
		before, err := m.ops.total()
		if err != nil {
			m.missed.add(fmt.Errorf("count job processes: %w", err))
		}
		pids, lerr := m.ops.list()
		if lerr != nil {
			m.missed.add(fmt.Errorf("list job processes: %w", lerr))
		}
		for _, pid := range pids {
			if m.hold(pid) {
				fresh = true
			}
		}
		if err != nil || lerr != nil {
			return fresh
		}
		after, err := m.ops.total()
		if err != nil {
			m.missed.add(fmt.Errorf("count job processes: %w", err))
			return fresh
		}
		if after == before {
			return fresh
		}
	}
	m.missed.add(errJobGrowing)
	return fresh
}

// hold opens pid and keeps the handle if it is a running member of the job without one yet.
func (m *jobMembers) hold(pid uint32) bool {
	if _, ok := m.held[pid]; ok {
		return false
	}
	if len(m.held) >= maxJobMembers {
		m.missed.add(errTooManyMembers)
		return false
	}
	h, err := m.ops.open(pid)
	if errors.Is(err, errProcessGone) {
		return false
	}
	if err != nil {
		m.missed.add(fmt.Errorf("open job process %d: %w", pid, err))
		return false
	}
	in, err := m.ops.member(h)
	if err != nil {
		m.missed.add(fmt.Errorf("check job process %d: %w", pid, err))
		m.release(pid, h)
		return false
	}
	if !in {
		// The listed process is gone and its id was reused by an unrelated one.
		m.release(pid, h)
		return false
	}
	done, err := m.ops.exited(h)
	if err != nil {
		m.missed.add(fmt.Errorf("wait for job process %d: %w", pid, err))
	}
	if done || err != nil {
		m.release(pid, h)
		return false
	}
	m.held[pid] = h
	return true
}

// reap releases the handles of processes that have exited and returns how many have not.
func (m *jobMembers) reap() int {
	for pid, h := range m.held {
		done, err := m.ops.exited(h)
		if err != nil {
			m.missed.add(fmt.Errorf("wait for job process %d: %w", pid, err))
		}
		if done || err != nil {
			delete(m.held, pid)
			m.release(pid, h)
		}
	}
	return len(m.held)
}

func (m *jobMembers) release(pid uint32, h uintptr) {
	if err := m.ops.close(h); err != nil {
		m.closing.add(fmt.Errorf("close handle of job process %d: %w", pid, err))
	}
}

// releaseAll closes every handle still held and returns the failures no verdict has reported.
func (m *jobMembers) releaseAll() error {
	for pid, h := range m.held {
		delete(m.held, pid)
		m.release(pid, h)
	}
	return errors.Join(m.missed.unreported(), m.closing.unreported())
}

// verdict completes what drainJob observed: a job with a process that may have gone untracked
// is never drained, however empty it looked. A failed handle close is only reported. Whenever the
// job is not drained the error is ErrJobNotDrained, whatever else it is, so callers can refuse to
// touch the job's files on that one check.
func (m *jobMembers) verdict(drained bool, err error) (bool, error) {
	if m.missed.any() {
		drained = false
	}
	err = errors.Join(err, m.missed.all(), m.closing.unreported())
	if !drained && !errors.Is(err, ErrJobNotDrained) {
		err = errors.Join(ErrJobNotDrained, err)
	}
	return drained, err
}

// errorSet keeps a bounded number of errors with distinct texts: polling meets the same failure
// again and again.
type errorSet struct {
	errs     []error
	dropped  int
	reported int // errs already returned by all or unreported
}

func (s *errorSet) add(err error) {
	for _, e := range s.errs {
		if e.Error() == err.Error() {
			return
		}
	}
	if len(s.errs) >= maxMemberErrors {
		s.dropped++
		return
	}
	s.errs = append(s.errs, err)
}

func (s *errorSet) any() bool { return len(s.errs) > 0 }

// all returns every kept error, reported before or not.
func (s *errorSet) all() error {
	s.reported = 0
	return s.unreported()
}

// unreported returns the errors kept since the last report.
func (s *errorSet) unreported() error {
	errs := append([]error(nil), s.errs[s.reported:]...)
	s.reported = len(s.errs)
	if s.dropped > 0 {
		errs = append(errs, fmt.Errorf("%d more job process errors", s.dropped))
		s.dropped = 0
	}
	return errors.Join(errs...)
}

// errListIncomplete means a query returned fewer ids than the job has processes.
var errListIncomplete = errors.New("incomplete process id list")

// decodeProcessIDs checks one answer to a process id list query before any of it is used.
// assigned and listed are the header's counts, ids the whole id area of the buffer, returned the
// byte count the call reported and header the size of the two counts. A list that did not fit
// comes back as far as it goes with errListIncomplete; returned is not checked then, since a
// truncated answer may report the size it wanted.
func decodeProcessIDs(assigned, listed uint32, ids []uintptr, returned, header, idSize uint32, truncated bool) ([]uint32, error) {
	if uint64(listed) > uint64(len(ids)) {
		return nil, fmt.Errorf("process id list claims %d ids in room for %d", listed, len(ids))
	}
	if listed > assigned {
		return nil, fmt.Errorf("process id list claims %d ids of %d processes", listed, assigned)
	}
	if !truncated {
		least := uint64(header) + uint64(listed)*uint64(idSize)
		most := uint64(header) + uint64(len(ids))*uint64(idSize)
		if uint64(returned) < least || uint64(returned) > most {
			return nil, fmt.Errorf("process id list is %d bytes, want %d to %d", returned, least, most)
		}
	}
	pids := make([]uint32, 0, listed)
	for _, id := range ids[:listed] {
		if id == 0 || uint64(id) > math.MaxUint32 {
			return nil, fmt.Errorf("process id list holds invalid id %d", id)
		}
		pids = append(pids, uint32(id))
	}
	if truncated || listed < assigned {
		return pids, fmt.Errorf("%w: %d of %d", errListIncomplete, listed, assigned)
	}
	return pids, nil
}

// listProcessIDs calls query with room for more and more ids until the list is complete or
// maxJobMembers is reached, where it returns what did fit with the error.
func listProcessIDs(query func(room int) ([]uint32, error)) ([]uint32, error) {
	for room := jobListStart; ; room = min(room*2, maxJobMembers) {
		pids, err := query(room)
		if !errors.Is(err, errListIncomplete) || room >= maxJobMembers {
			return pids, err
		}
	}
}
