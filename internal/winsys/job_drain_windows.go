package winsys

// Drain waits, at most jobDrainLimit, to see the job hold no running process, terminating it
// once if anything is left; TerminateJobObject is asynchronous, so a process ended a moment ago
// may still hold files open. drained reports whether the job was seen empty: only then may a
// caller remove files its processes used. A failed termination is still returned when the job
// emptied afterwards (drained true); a failed count or a timeout (ErrJobNotDrained) returns
// drained false. Drain does not close the job.
func (j *Job) Drain() (drained bool, err error) {
	return drainJob(j.ActiveProcesses, j.Terminate, jobDrainLimit, jobDrainPoll)
}
