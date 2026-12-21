// Package winsys holds the Win32 pieces fazai's Windows build shares across packages: process
// containment with Job Objects, agent executable resolution and other native helpers. It is the
// Windows counterpart of the POSIX calls the Linux build makes in place.
package winsys

import (
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// JobMode says what happens to a job's processes once fazai lets go of it.
type JobMode int

const (
	// Contained jobs kill every process still in them when the job is closed, also when the
	// daemon crashes, so nothing a command or an agent started can outlive it.
	Contained JobMode = iota
	// Detached jobs leave their processes running after Close: a helper that hands its work to
	// a long-lived program (an app it launched) must not take that program down when it ends.
	// Terminate still ends everything while the job is held.
	Detached
)

// ErrClosed is returned when a job or process has already been closed.
var ErrClosed = errors.New("job object is closed")

// ErrBatchFile is returned by Start for a .bat or .cmd path, which CreateProcess would run
// through cmd.exe. Resolve agent shims with ResolveAgent; run approved shell lines with an
// explicit cmd.exe argv.
var ErrBatchFile = errors.New("batch files are not started directly")

// errNotSoleThread means a process created suspended did not have exactly one thread.
var errNotSoleThread = errors.New("want exactly one thread while suspended")

// abortReapLimit bounds how long a failed Start waits for os/exec to finish reaping the killed
// child: a caller-supplied stdin reader that never returns would otherwise hold Start forever.
const abortReapLimit = 5 * time.Second

// jobAccounting mirrors JOBOBJECT_BASIC_ACCOUNTING_INFORMATION: four LARGE_INTEGER times then four
// DWORD counters, 48 bytes with no padding on 386 and amd64.
type jobAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

// Documented Win32 sizes, checked at compile time below and again in the tests.
const (
	jobAccountingSize = 48
	// sizeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION): 144 on 64-bit, 112 on 32-bit.
	extendedLimitSize = 112 + 32*(unsafe.Sizeof(uintptr(0))/8)
	// sizeof(THREADENTRY32): seven DWORD/LONG fields on every architecture.
	threadEntrySize = 28
)

var (
	_ [jobAccountingSize - unsafe.Sizeof(jobAccounting{})]byte
	_ [unsafe.Sizeof(jobAccounting{}) - jobAccountingSize]byte
	_ [extendedLimitSize - unsafe.Sizeof(windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{})]byte
	_ [unsafe.Sizeof(windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}) - extendedLimitSize]byte
	_ [threadEntrySize - unsafe.Sizeof(windows.ThreadEntry32{})]byte
	_ [unsafe.Sizeof(windows.ThreadEntry32{}) - threadEntrySize]byte
)

// GetProcessIdOfThread is not wrapped by x/sys/windows. It takes a handle by value and returns a
// DWORD, so calling it passes no Go pointer.
var procGetProcessIdOfThread = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessIdOfThread")

// Seams for failure tests; production code never changes them.
var (
	assignToJob   = windows.AssignProcessToJobObject
	resumeProcess = resumeInitialThread
)

// Job is a Job Object: every process started in it, and every process those start, can be ended
// together. It stands in for setpgid + kill(-pgid).
type Job struct {
	mu      sync.Mutex
	h       windows.Handle
	members jobMembers // guarded by mu
}

// NewJob creates an anonymous, unnamed job. Contained jobs kill on close; neither mode allows a
// child to break away, so CREATE_BREAKAWAY_FROM_JOB fails inside them.
func NewJob(mode JobMode) (*Job, error) {
	if mode != Contained && mode != Detached {
		return nil, fmt.Errorf("unknown job mode %d", mode)
	}
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	if mode == Contained {
		if err := setKillOnClose(h); err != nil {
			_ = windows.CloseHandle(h)
			return nil, fmt.Errorf("configure job object: %w", err)
		}
	}
	return &Job{h: h, members: newJobMembers(jobMemberOps(h))}, nil
}

func setKillOnClose(h windows.Handle) error {
	info := new(windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION)
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	var pin runtime.Pinner
	pin.Pin(info)
	defer pin.Unpin()
	// ABI: info is a heap JOBOBJECT_EXTENDED_LIMIT_INFORMATION (size asserted above), pinned so
	// the uintptr stays valid for this synchronous call; the kernel copies it before returning.
	_, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(info)), uint32(unsafe.Sizeof(*info)))
	runtime.KeepAlive(info)
	return err
}

// Terminate ends every process in the job with exit code 1. A closed job is an error: its
// processes are no longer reachable through fazai. It first takes a handle to each of them, so
// Drain can wait until they have really exited; failing to is reported by Drain (or Close), never
// a reason not to terminate. Ending the processes goes through the job alone, never through a pid.
func (j *Job) Terminate() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return ErrClosed
	}
	j.members.capture()
	if err := windows.TerminateJobObject(j.h, 1); err != nil {
		return fmt.Errorf("terminate job: %w", err)
	}
	return nil
}

// ActiveProcesses reports how many processes are still running in the job.
func (j *Job) ActiveProcesses() (uint32, error) {
	info, err := j.accounting()
	if err != nil {
		return 0, err
	}
	return info.ActiveProcesses, nil
}

// accounting returns the job's process counters.
func (j *Job) accounting() (jobAccounting, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return jobAccounting{}, ErrClosed
	}
	return queryAccounting(j.h)
}

// queryAccounting reads the counters of job h, which the caller keeps open.
func queryAccounting(h windows.Handle) (jobAccounting, error) {
	info := new(jobAccounting)
	var pin runtime.Pinner
	pin.Pin(info)
	defer pin.Unpin()
	// ABI: info is a heap JOBOBJECT_BASIC_ACCOUNTING_INFORMATION mirror (48 bytes, asserted
	// above), pinned so the uintptr stays valid while the kernel fills it in this call.
	err := windows.QueryInformationJobObject(h, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(info)), uint32(unsafe.Sizeof(*info)), nil)
	runtime.KeepAlive(info)
	if err != nil {
		return jobAccounting{}, fmt.Errorf("query job: %w", err)
	}
	return *info, nil
}

// Close releases the job. A Contained job ends every process still in it; a Detached one leaves
// them running. It also releases the process handles still held for Drain and returns failures
// to take or release them that Drain did not report. Closing twice is a no-op.
func (j *Job) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return nil
	}
	err := windows.CloseHandle(j.h)
	j.h = 0
	if err != nil {
		err = fmt.Errorf("close job: %w", err)
	}
	return errors.Join(err, j.members.releaseAll())
}

// assign puts the process behind p in the job.
func (j *Job) assign(p windows.Handle) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.h == 0 {
		return ErrClosed
	}
	return assignToJob(j.h, p)
}

// Process is a command started inside its own job. It keeps a handle to the leader, so waiting
// and terminating never go through a pid that could be reused.
type Process struct {
	job *Job
	pid int

	mu      sync.Mutex
	h       windows.Handle // leader handle; closed once Close ran and no WaitExit is in flight
	waiters int
	closed  bool
}

// Start runs cmd inside a new job of the given mode. The child is created suspended, put in the
// job and only then resumed, so neither it nor anything it starts ever runs outside the job.
//
// On success the caller owns cmd as usual (it must call cmd.Wait) and must Close the Process
// after cmd.Wait returns. On failure after the child was created, Start kills and reaps it
// itself: the caller must not call cmd.Wait.
//
// A .bat or .cmd path is refused: CreateProcess would hand it to cmd.exe and its arguments to
// cmd.exe's parser. Resolve agent shims with ResolveAgent, and run approved shell lines with an
// explicit cmd.exe argv.
func Start(cmd *exec.Cmd, mode JobMode) (*Process, error) {
	if cmd.Process != nil {
		return nil, errors.New("start in job: command already started")
	}
	if isBatchFile(cmd.Path) {
		return nil, fmt.Errorf("start in job: %s: %w", cmd.Path, ErrBatchFile)
	}
	job, err := NewJob(mode)
	if err != nil {
		return nil, err
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
	if err := cmd.Start(); err != nil {
		_ = job.Close()
		return nil, err
	}
	pid := cmd.Process.Pid
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return nil, abortStart(cmd, job, 0, fmt.Errorf("start in job: invalid process id %d", pid))
	}
	// The child is suspended and os/exec holds its handle unwaited, so pid still names it.
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|
		windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil, abortStart(cmd, job, 0, fmt.Errorf("open process %d: %w", pid, err))
	}
	if err := job.assign(h); err != nil {
		return nil, abortStart(cmd, job, h, fmt.Errorf("assign process %d to job: %w", pid, err))
	}
	if err := resumeProcess(uint32(pid)); err != nil {
		return nil, abortStart(cmd, job, h, fmt.Errorf("resume process %d: %w", pid, err))
	}
	return &Process{job: job, pid: pid, h: h}, nil
}

// abortStart kills a child that never ran user code, reaps it and releases what Start acquired.
// The reap is bounded: os/exec's Wait also waits for its I/O goroutines, and a caller's stdin
// reader may never return.
func abortStart(cmd *exec.Cmd, job *Job, h windows.Handle, cause error) error {
	errs := []error{cause}
	// The job may not hold the child (assignment failed): kill it through os/exec's own handle.
	if err := cmd.Process.Kill(); err != nil {
		errs = append(errs, fmt.Errorf("kill suspended process: %w", err))
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait() // the status of a child that never ran is meaningless
		close(reaped)
	}()
	select {
	case <-reaped:
	case <-time.After(abortReapLimit):
		errs = append(errs, fmt.Errorf("reap killed process: its I/O was still open after %v", abortReapLimit))
	}
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
	if err := job.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// resumeInitialThread resumes the one thread of a process created suspended. os/exec does not
// keep the thread handle, so the thread is found by owner in a snapshot; the pid cannot be reused
// meanwhile because the caller holds a process handle. The whole snapshot is read and checked
// before anything is resumed, and the opened thread's owner is verified again, since a thread
// id can be reused once its thread exits.
func resumeInitialThread(pid uint32) error {
	// LazyProc.Call panics when the export is missing; Find reports it as an error instead.
	if err := procGetProcessIdOfThread.Find(); err != nil {
		return fmt.Errorf("find GetProcessIdOfThread: %w", err)
	}
	tid, err := soleThread(pid)
	if err != nil {
		return err
	}
	th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME|windows.THREAD_QUERY_LIMITED_INFORMATION, false, tid)
	if err != nil {
		return fmt.Errorf("open thread %d: %w", tid, err)
	}
	defer windows.CloseHandle(th)
	owner, _, callErr := procGetProcessIdOfThread.Call(uintptr(th))
	if owner == 0 {
		return fmt.Errorf("owner of thread %d: %w", tid, callErr)
	}
	if owner != uintptr(pid) {
		return fmt.Errorf("thread %d belongs to process %d, not %d", tid, owner, pid)
	}
	prev, err := windows.ResumeThread(th)
	if err != nil {
		return fmt.Errorf("resume thread %d: %w", tid, err)
	}
	if prev != 1 {
		// 0: it was not suspended by us; >1: someone else holds it suspended too.
		return fmt.Errorf("thread %d had suspend count %d, want 1", tid, prev)
	}
	return nil
}

// soleThread returns the id of the only thread pid has, reading the full snapshot first.
func soleThread(pid uint32) (uint32, error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return 0, fmt.Errorf("snapshot threads: %w", err)
	}
	defer windows.CloseHandle(snap)
	var te windows.ThreadEntry32
	// ABI: THREADENTRY32 (28 bytes, asserted above) requires dwSize set before the first call;
	// x/sys passes &te directly to the syscall, which the compiler keeps valid for its duration.
	te.Size = uint32(unsafe.Sizeof(te))
	var tids []uint32
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID == pid {
			tids = append(tids, te.ThreadID)
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return 0, fmt.Errorf("walk threads: %w", err)
	}
	if len(tids) != 1 {
		return 0, fmt.Errorf("process %d has %d threads: %w", pid, len(tids), errNotSoleThread)
	}
	return tids[0], nil
}

// Pid is the leader's process id, for logs and messages only.
func (p *Process) Pid() int { return p.pid }

// Job is the job holding the leader and its descendants.
func (p *Process) Job() *Job { return p.job }

// WaitExit blocks until the leader has exited. It does not reap it: os/exec's cmd.Wait still
// collects the status, and the job stays usable, so stragglers can be ended after the leader.
func (p *Process) WaitExit() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrClosed
	}
	p.waiters++
	h := p.h
	p.mu.Unlock()

	ev, err := windows.WaitForSingleObject(h, windows.INFINITE)

	p.mu.Lock()
	p.waiters--
	p.releaseLocked()
	p.mu.Unlock()
	if err != nil {
		return fmt.Errorf("wait for process %d: %w", p.pid, err)
	}
	if ev != windows.WAIT_OBJECT_0 {
		return fmt.Errorf("wait for process %d: unexpected result %#x", p.pid, ev)
	}
	return nil
}

// Terminate ends the leader and every process in its job.
func (p *Process) Terminate() error { return p.job.Terminate() }

// Close releases the job (a Contained job ends what is left in it) and the leader handle. A
// WaitExit in flight keeps the handle until it returns. Closing twice is a no-op.
func (p *Process) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.releaseLocked()
	p.mu.Unlock()
	return p.job.Close()
}

func (p *Process) releaseLocked() {
	if p.closed && p.waiters == 0 && p.h != 0 {
		_ = windows.CloseHandle(p.h)
		p.h = 0
	}
}

// isBatchFile reports whether CreateProcess would run path through cmd.exe. Trailing dots and
// spaces are ignored as Windows ignores them.
func isBatchFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimRight(path, ". ")))
	return ext == ".bat" || ext == ".cmd"
}
