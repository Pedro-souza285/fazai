package winsys

// Drain waits, at most jobDrainLimit in total, until the job holds no running process and every
// process seen in it has exited, terminating the job if anything is left. TerminateJobObject is
// asynchronous, and the job stops counting a process before that process has let go of its files,
// so Drain also waits on the handles Terminate and its own polls took.
//
// drained reports whether that was observed: only then may a caller remove files the job's
// processes used. A failed termination or handle close is still returned when the job emptied
// (drained true). A failed count, a process that could not be tracked, a closed job or a timeout
// returns drained false, always with ErrJobNotDrained joined to the cause. Drain does not
// close the job; handles of processes that outlast it are released by Close.
//
// One gap remains: a process that exited by itself before anything listed the job, or that was
// started and ended between two listings, was never seen and is not waited for.
func (j *Job) Drain() (drained bool, err error) {
	drained, err = drainJob(j.observe, j.Terminate, jobDrainLimit, jobDrainPoll)
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.members.verdict(drained, err)
}

// observe takes handles to new processes, releases those of exited ones and counts what is
// left, all under one lock so that Close cannot release a handle in between.
func (j *Job) observe() (jobState, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return jobState{}, ErrClosed
	}
	var s jobState
	s.fresh = j.members.capture()
	s.exiting = j.members.reap()
	info, err := queryAccounting(j.h)
	s.active = info.ActiveProcesses
	return s, err
}
