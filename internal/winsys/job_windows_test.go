package winsys

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestABISizes(t *testing.T) {
	want := map[string]uintptr{"amd64": 144, "arm64": 144, "386": 112}[runtime.GOARCH]
	if want == 0 {
		t.Skipf("no documented size for %s", runtime.GOARCH)
	}
	if got := unsafe.Sizeof(windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}); got != want {
		t.Errorf("JOBOBJECT_EXTENDED_LIMIT_INFORMATION is %d bytes, want %d", got, want)
	}
	if got := unsafe.Sizeof(jobAccounting{}); got != 48 {
		t.Errorf("JOBOBJECT_BASIC_ACCOUNTING_INFORMATION is %d bytes, want 48", got)
	}
	if got := unsafe.Offsetof(jobAccounting{}.ActiveProcesses); got != 40 {
		t.Errorf("ActiveProcesses at offset %d, want 40", got)
	}
	if got := unsafe.Sizeof(windows.ThreadEntry32{}); got != 28 {
		t.Errorf("THREADENTRY32 is %d bytes, want 28", got)
	}
}

// A process that exits at once was still in the job: it was assigned while suspended, so the
// PR's start-then-assign race (exit or spawn before AssignProcessToJobObject) cannot happen.
func TestStartFastExitRunsInsideJob(t *testing.T) {
	c := helperCmd(t, "exit")
	p := startInJob(t, c, Contained)
	if err := p.WaitExit(); err != nil {
		t.Fatalf("WaitExit: %v", err)
	}
	info, err := p.Job().accounting()
	if err != nil {
		t.Fatal(err)
	}
	if info.TotalProcesses != 1 || info.ActiveProcesses != 0 {
		t.Fatalf("job accounting total=%d active=%d, want 1 and 0", info.TotalProcesses, info.ActiveProcesses)
	}
	reap(t, c)
	if code := c.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
}

// readPid returns the descendant pid a spawn helper prints.
func readPid(t *testing.T, r *bufio.Reader) int {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("read descendant pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	// Callers narrow it to a DWORD.
	if err != nil || pid <= 0 || uint64(pid) > math.MaxUint32 {
		t.Fatalf("bad descendant pid %q: %v", line, err)
	}
	return pid
}

func TestTerminateEndsImmediateDescendants(t *testing.T) {
	c := helperCmd(t, "spawn")
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := startInJob(t, c, Contained)
	child := openPid(t, readPid(t, bufio.NewReader(out)))
	if n, err := p.Job().ActiveProcesses(); err != nil || n != 2 {
		t.Fatalf("ActiveProcesses = %d, %v; want 2", n, err)
	}
	if err := p.Terminate(); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	if err := p.WaitExit(); err != nil {
		t.Fatalf("WaitExit: %v", err)
	}
	if !exitedWithin(t, child, 10*time.Second) {
		t.Fatal("descendant survived Terminate")
	}
	reap(t, c)
	if code := c.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit code %d, want 1", code)
	}
}

func TestContainedCloseEndsOrphanedDescendant(t *testing.T) {
	c := helperCmd(t, "spawn-exit")
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := startInJob(t, c, Contained)
	child := openPid(t, readPid(t, bufio.NewReader(out)))
	if err := p.WaitExit(); err != nil {
		t.Fatalf("WaitExit: %v", err)
	}
	reap(t, c)
	if n, err := p.Job().ActiveProcesses(); err != nil || n != 1 {
		t.Fatalf("ActiveProcesses after leader exit = %d, %v; want 1", n, err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !exitedWithin(t, child, 10*time.Second) {
		t.Fatal("descendant survived closing a Contained job")
	}
}

func TestDetachedCloseLeavesDescendantRunning(t *testing.T) {
	c := helperCmd(t, "spawn-exit")
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := startInJob(t, c, Detached)
	child := openPid(t, readPid(t, bufio.NewReader(out)))
	if err := p.WaitExit(); err != nil {
		t.Fatalf("WaitExit: %v", err)
	}
	reap(t, c)
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if exitedWithin(t, child, 300*time.Millisecond) {
		t.Fatal("closing a Detached job ended its descendant")
	}
	// openPid's cleanup terminates the descendant.
}

func TestBreakawayIsDenied(t *testing.T) {
	for _, mode := range []JobMode{Contained, Detached} {
		c := helperCmd(t, "breakaway")
		var out bytes.Buffer
		c.Stdout = &out
		p := startInJob(t, c, mode)
		if err := p.WaitExit(); err != nil {
			t.Fatalf("WaitExit: %v", err)
		}
		reap(t, c)
		if got := out.String(); got != "denied" {
			t.Fatalf("mode %d: breakaway result %q, want denied", mode, got)
		}
	}
}

func TestTerminateUnblocksWaitExit(t *testing.T) {
	c := helperCmd(t, "sleep")
	p := startInJob(t, c, Contained)
	waited := make(chan error, 1)
	go func() { waited <- p.WaitExit() }()
	if err := p.Terminate(); err != nil {
		t.Fatalf("Terminate: %v", err)
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("WaitExit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitExit did not return after Terminate")
	}
	reap(t, c)
	if code := c.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit code %d, want 1", code)
	}
}

func TestRepeatedCleanup(t *testing.T) {
	c := helperCmd(t, "exit")
	p := startInJob(t, c, Contained)
	if err := p.WaitExit(); err != nil {
		t.Fatal(err)
	}
	reap(t, c)
	for i := 0; i < 2; i++ {
		if err := p.Close(); err != nil {
			t.Fatalf("Close #%d: %v", i+1, err)
		}
	}
	if err := p.Job().Close(); err != nil {
		t.Fatalf("Job.Close after Close: %v", err)
	}
	if err := p.Terminate(); !errors.Is(err, ErrClosed) {
		t.Fatalf("Terminate after Close = %v, want ErrClosed", err)
	}
	if err := p.WaitExit(); !errors.Is(err, ErrClosed) {
		t.Fatalf("WaitExit after Close = %v, want ErrClosed", err)
	}
	if _, err := p.Job().ActiveProcesses(); !errors.Is(err, ErrClosed) {
		t.Fatalf("ActiveProcesses after Close = %v, want ErrClosed", err)
	}
}

func TestStartRefusesBatchFiles(t *testing.T) {
	for _, path := range []string{`C:\tools\codex.cmd`, `C:\tools\x.BAT`, `C:\tools\x.cmd. `} {
		c := exec.Command(path)
		if _, err := Start(c, Contained); !errors.Is(err, ErrBatchFile) {
			t.Fatalf("Start(%q) = %v, want ErrBatchFile", path, err)
		}
		if c.Process != nil {
			t.Fatalf("Start(%q) created a process", path)
		}
	}
}

func TestStartMissingExecutable(t *testing.T) {
	c := exec.Command(filepath.Join(t.TempDir(), "missing.exe"))
	if _, err := Start(c, Contained); err == nil {
		t.Fatal("Start of a missing executable succeeded")
	}
	if c.Process != nil {
		t.Fatal("a process was created")
	}
}

func TestStartRefusesStartedCommand(t *testing.T) {
	c := helperCmd(t, "exit")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reap(t, c) })
	if _, err := Start(c, Contained); err == nil {
		t.Fatal("Start of a started command succeeded")
	}
}

func TestStartPassesArgumentsVerbatimFromPathWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "dir with spaces")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exe := copyHelper(t, dir, "helper app.exe")
	args := []string{"", "a b", `"quoted"`, `back\slash\`, `x\"y`, `&|<>^%PATH%!`, "ünï cödé", `C:\Program Files\x`}
	c := helperCmdAt(exe, "args", args...)
	var out bytes.Buffer
	c.Stdout = &out
	p := startInJob(t, c, Contained)
	if err := p.WaitExit(); err != nil {
		t.Fatal(err)
	}
	reap(t, c)
	var got []string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode %q: %v", out.String(), err)
	}
	if !reflect.DeepEqual(got, args) {
		t.Fatalf("child got %q, want %q", got, args)
	}
}

func TestCloseDuringWaitExitEndsContainedProcess(t *testing.T) {
	c := helperCmd(t, "sleep")
	p := startInJob(t, c, Contained)
	waited := make(chan error, 1)
	go func() { waited <- p.WaitExit() }()
	// Close only once WaitExit holds its handle reference, so the in-flight path is what runs.
	deadline := time.Now().Add(10 * time.Second)
	for {
		p.mu.Lock()
		n := p.waiters
		p.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("WaitExit never registered as a waiter")
		}
		time.Sleep(time.Millisecond)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("WaitExit: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitExit did not return after Close")
	}
	p.mu.Lock()
	h := p.h
	p.mu.Unlock()
	if h != 0 {
		t.Fatal("leader handle still open after Close and the last WaitExit")
	}
	reap(t, c)
}

// A failure after the child exists kills it before it runs any code and reaps it: the "args"
// role would print its arguments if it had run.
func TestStartFailureKillsAndReapsUnrunChild(t *testing.T) {
	errAssign := errors.New("injected assign failure")
	errResume := errors.New("injected resume failure")
	cases := []struct {
		name   string
		inject func(called *bool)
		want   error
	}{
		{"assign", func(called *bool) {
			assignToJob = func(windows.Handle, windows.Handle) error { *called = true; return errAssign }
		}, errAssign},
		{"resume", func(called *bool) {
			resumeProcess = func(uint32) error { *called = true; return errResume }
		}, errResume},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() {
				assignToJob = windows.AssignProcessToJobObject
				resumeProcess = resumeInitialThread
			})
			called := false
			tc.inject(&called)
			c := helperCmd(t, "args", "should-not-print")
			var out bytes.Buffer
			c.Stdout = &out
			_, err := Start(c, Contained)
			if !called {
				t.Fatalf("the injected %s step was never reached (err %v)", tc.name, err)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Start = %v, want the injected %s failure", err, tc.name)
			}
			if c.ProcessState == nil {
				t.Fatal("the child was not reaped")
			}
			if c.ProcessState.ExitCode() == 0 {
				t.Fatal("the child exited cleanly: it ran")
			}
			if out.Len() != 0 {
				t.Fatalf("the child ran and printed %q", out.String())
			}
		})
	}
}

// procSuspendThread is SuspendThread, which x/sys/windows does not wrap: a handle in, a DWORD out.
var procSuspendThread = windows.NewLazySystemDLL("kernel32.dll").NewProc("SuspendThread")

// Deterministic form of the race check: at the moment Start assigns the job the child has one
// thread and that thread is suspended exactly once, so it has not run a single instruction.
func TestStartAssignsWhileSuspended(t *testing.T) {
	if err := procSuspendThread.Find(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { assignToJob = windows.AssignProcessToJobObject })
	checked := false
	assignToJob = func(job, proc windows.Handle) error {
		checked = true
		pid, err := windows.GetProcessId(proc)
		if err != nil {
			return fmt.Errorf("test: process id: %w", err)
		}
		tid, err := soleThread(pid)
		if err != nil {
			return fmt.Errorf("test: %w", err)
		}
		th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, tid)
		if err != nil {
			return fmt.Errorf("test: open thread: %w", err)
		}
		defer windows.CloseHandle(th)
		prev, _, callErr := procSuspendThread.Call(uintptr(th))
		if prev == uintptr(^uint32(0)) {
			return fmt.Errorf("test: suspend thread: %w", callErr)
		}
		if _, err := windows.ResumeThread(th); err != nil {
			return fmt.Errorf("test: undo suspend: %w", err)
		}
		if prev != 1 {
			return fmt.Errorf("test: suspend count before assignment %d, want 1", prev)
		}
		return windows.AssignProcessToJobObject(job, proc)
	}
	c := helperCmd(t, "exit")
	p := startInJob(t, c, Contained)
	if !checked {
		t.Fatal("assignment hook not reached")
	}
	if err := p.WaitExit(); err != nil {
		t.Fatal(err)
	}
	reap(t, c)
	if code := c.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("exit code %d, want 0", code)
	}
}

func TestSoleThreadRejectsMultithreadedProcess(t *testing.T) {
	// The test process itself runs several threads; a suspended new process has exactly one.
	if _, err := soleThread(uint32(os.Getpid())); !errors.Is(err, errNotSoleThread) {
		t.Fatalf("soleThread(self) = %v, want errNotSoleThread", err)
	}
}
