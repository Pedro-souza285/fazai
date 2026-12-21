package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Windows RPC process tests: the Job Object takes the place of the POSIX process group. They
// prove containment by handle-owned termination rather than pidfds.

// rpcStragglerRecord is what the straggler fake writes to its pidfile. Windows tests never
// signal by pid: the job ends the straggler, so the pid is only checked for exit.
func rpcStragglerRecord(pid int) string { return strconv.Itoa(pid) }

// rpcProcStartTime returns the creation time of the running process pid as a decimal FILETIME,
// so a pid read back later can be checked against the process this test saw. A pid that names
// no process, or a process that has already exited (its object kept alive only by someone's
// handle), is os.ErrNotExist; anything else (access denied, a failed query) is a genuine error.
// The handle is held across the exit check and the query, so both read the same process.
func rpcProcStartTime(pid int) (string, error) {
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return "", fmt.Errorf("invalid process id %d", pid)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return "", fmt.Errorf("process %d: %w", pid, os.ErrNotExist)
		}
		return "", fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)
	ev, err := windows.WaitForSingleObject(h, 0)
	if err != nil {
		return "", fmt.Errorf("check process %d: %w", pid, err)
	}
	switch ev {
	case windows.WAIT_OBJECT_0:
		return "", fmt.Errorf("process %d has exited: %w", pid, os.ErrNotExist)
	case uint32(windows.WAIT_TIMEOUT):
	default:
		return "", fmt.Errorf("check process %d: unexpected wait result %#x", pid, ev)
	}
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return "", fmt.Errorf("process %d times: %w", pid, err)
	}
	return strconv.FormatUint(uint64(creation.HighDateTime)<<32|uint64(creation.LowDateTime), 10), nil
}

// waitRPCPIDDead waits for pid to exit. Windows has no zombies to tell apart: an exited process
// whose handle fazai released is simply gone.
func waitRPCPIDDead(t *testing.T, pid int, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if processGone(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d still running", pid)
}

func TestRPCProcStartTimeWindows(t *testing.T) {
	t.Run("self is stable", func(t *testing.T) {
		a, err := rpcProcStartTime(os.Getpid())
		if err != nil || a == "" || a == "0" {
			t.Fatalf("start time = %q, %v", a, err)
		}
		b, err := rpcProcStartTime(os.Getpid())
		if err != nil || b != a {
			t.Fatalf("second read = %q, %v; want %q", b, err, a)
		}
	})
	t.Run("invalid pid", func(t *testing.T) {
		for _, pid := range []int{0, -1} {
			if _, err := rpcProcStartTime(pid); err == nil || errors.Is(err, os.ErrNotExist) {
				t.Errorf("pid %d: err = %v, want a genuine error", pid, err)
			}
		}
	})
	t.Run("exited child", func(t *testing.T) {
		child := idleChildCommand()
		// Registered before Start: a fatal anywhere below still kills and reaps the child.
		var reapOnce sync.Once
		reap := func() {
			reapOnce.Do(func() {
				if child.Process != nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			})
		}
		t.Cleanup(reap)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		pid := child.Process.Pid
		if pid <= 0 || uint64(pid) > math.MaxUint32 {
			t.Fatalf("invalid child pid %d", pid)
		}
		// A handle of our own keeps the exited process object, and so its pid, from going
		// away: the exited branch is checked on the very process, not a reused pid.
		h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = windows.CloseHandle(h) })
		before, err := rpcProcStartTime(pid)
		if err != nil || before == "" {
			t.Fatalf("running child: %q, %v", before, err)
		}
		reap()
		if _, err := rpcProcStartTime(pid); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("exited child: err = %v, want os.ErrNotExist", err)
		}
	})
}

func TestRPCWindowsBlockedWriteCancelEndsJob(t *testing.T) {
	// The leader never reads stdin and keeps a straggler: a write larger than the pipe blocks
	// with no deadline on Windows, and only the cancel's job termination may release it.
	p, cleanups := startRPCTest(t, context.Background(), "stragglersleep", nil)
	pid := rpcStragglerPID(t, p)
	leader := p.cmd.Process.Pid
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	msg := rpcMessage{ID: json.RawMessage(`1`), Method: "echo", Params: json.RawMessage(`"` + strings.Repeat("a", 512<<10) + `"`)}
	errCh := make(chan error, 1)
	go func() { errCh <- p.send(ctx, msg) }()
	// The send holds the write lock from before its write starts until it returns.
	deadline := time.Now().Add(5 * time.Second)
	for len(p.writeSem) == 0 {
		select {
		case err := <-errCh:
			t.Fatalf("send returned before it blocked: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("send never acquired the write lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // let the write block on the full pipe
	select {
	case err := <-errCh:
		t.Fatalf("a write larger than the pipe returned without a reader: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("send error = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("blocked send did not return after cancellation")
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitGone(t, leader)
	waitGone(t, pid)
	// The kill was fazai's own and the job was released cleanly: nothing to report.
	if err := p.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
}

// rpcStragglerPID reads the pid from the straggler fake's notification.
func rpcStragglerPID(t *testing.T, p *rpcProcess) int {
	t.Helper()
	m := rpcRecv(t, p)
	if m.Method != "straggler" {
		t.Fatalf("notification = %+v", m)
	}
	var params struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(m.Params, &params); err != nil || params.PID <= 0 {
		t.Fatalf("params = %q (%v)", string(m.Params), err)
	}
	if params.PID == p.cmd.Process.Pid {
		t.Fatal("straggler reported the leader pid")
	}
	return params.PID
}

func TestRPCWindowsNaturalExitStragglerEndedByJob(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "straggler", nil)
	pid := rpcStragglerPID(t, p)
	start := time.Now()
	waitRPCDone(t, p, drainTimeout)
	if elapsed := time.Since(start); elapsed >= drainTimeout {
		t.Fatalf("Done waited for the drain timeout (%v): straggler was not ended", elapsed)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitGone(t, pid)
}

func TestRPCWindowsEOFEndsLeaderAndStraggler(t *testing.T) {
	p, cleanups := startRPCTest(t, context.Background(), "stragglerclose", nil)
	pid := rpcStragglerPID(t, p)
	leader := p.cmd.Process.Pid
	waitRPCDone(t, p, 5*time.Second)
	if _, err := recvRPCTimeout(t, p, time.Second); !errors.Is(err, errRPCStdoutClosed) {
		t.Fatalf("recv error = %v, want errRPCStdoutClosed", err)
	}
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitGone(t, leader)
	waitGone(t, pid)
}

func TestRPCWindowsCancelEndsLeaderAndStraggler(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, cleanups := startRPCTest(t, ctx, "stragglersleep", nil)
	pid := rpcStragglerPID(t, p)
	leader := p.cmd.Process.Pid
	cancel()
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	waitGone(t, leader)
	waitGone(t, pid)
}

func TestRPCWindowsGroupKillFailurePropagates(t *testing.T) {
	denied := windows.ERROR_ACCESS_DENIED
	for _, tc := range []struct {
		name       string
		afterFirst error
	}{
		{"persistent failure", denied},
		{"failure then released job", winsys.ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cleanups, kills atomic.Int32
			launch := rpcTestLaunch(t, "sleeper", &cleanups)
			p, err := startRPCProcessWithKill(context.Background(), launch, func(*procGroup) error {
				if kills.Add(1) == 1 {
					return denied
				}
				return tc.afterFirst
			})
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			// Cleanup goes through the job handle fazai owns, never a pid.
			t.Cleanup(func() { _ = p.Close() })
			leader := p.cmd.Process.Pid

			// The sleeper ignores stdin EOF: only the leader fallback can end it promptly.
			p.kill()
			waitRPCDone(t, p, 2*time.Second)
			waitGone(t, leader)
			if got := cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
			if got := kills.Load(); got < 2 {
				t.Fatalf("fake group kill called %d times, want both kill() and waitLoop paths", got)
			}
			_, err = recvRPCTimeout(t, p, time.Second)
			var ke *tools.GroupKillError
			if !errors.Is(err, ErrClosed) || !errors.As(err, &ke) || !errors.Is(err, denied) {
				t.Fatalf("recv error = %v, want ErrClosed and *tools.GroupKillError wrapping access denied", err)
			}
			closeErr := p.Close()
			if !errors.As(closeErr, &ke) || !errors.Is(closeErr, denied) {
				t.Fatalf("Close error = %v, want *tools.GroupKillError preserving access denied", closeErr)
			}
			afterReap := kills.Load()
			p.kill()
			if got := kills.Load(); got != afterReap {
				t.Fatalf("post-reap kill reached the job again: calls %d, want %d", got, afterReap)
			}
		})
	}
}

func TestRPCWindowsNoKillAfterRelease(t *testing.T) {
	var cleanups, kills atomic.Int32
	launch := rpcTestLaunch(t, "finalexit", &cleanups)
	p, err := startRPCProcessWithKill(context.Background(), launch, func(g *procGroup) error {
		kills.Add(1)
		return defaultRPCKillGroup(g)
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
	before := kills.Load()
	p.kill()
	if got := kills.Load(); got != before {
		t.Fatalf("kill after the job was released reached it: calls %d, want %d", got, before)
	}
	// The released job is closed for good: terminating it again is refused, not retried.
	if err := defaultRPCKillGroup(p.group); !groupGone(err) {
		t.Fatalf("terminate after release = %v, want winsys.ErrClosed", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
}

func TestRPCWindowsShimArgvExact(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fake dir with spaces")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	shim := writeFakeAgentShim(t, dir, "agent", []string{rpcFakeEnv + "=argv"})
	args := []string{
		"plain", "with space", "", `quote"inside`, `trailing\`, `back\\slash`, `C:\Program Files\x`,
		"%PATH%", "a&b|c<d>e^f", "!bang!", "ünïcødé ✓", `{"json":"value","n":[1,2]}`, "-flag=x y",
	}
	var cleanups atomic.Int32
	launch := rpcLaunch{
		exe:     shim,
		args:    args,
		env:     []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")},
		cwd:     t.TempDir(),
		cleanup: func() error { cleanups.Add(1); return nil },
	}
	p, err := startRPCProcess(context.Background(), launch)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	m := rpcRecv(t, p)
	var got []string
	if m.Method != "argv" || json.Unmarshal(m.Params, &got) != nil {
		t.Fatalf("message = %+v", m)
	}
	if !reflect.DeepEqual(got, args) {
		t.Fatalf("argv = %q\nwant %q", got, args)
	}
	if !strings.EqualFold(filepath.Base(p.cmd.Path), "agent.exe") {
		t.Fatalf("started %q, want the shim's target, never cmd.exe", p.cmd.Path)
	}
	waitRPCDone(t, p, 5*time.Second)
	if got := cleanups.Load(); got != 1 {
		t.Fatalf("cleanup ran %d times", got)
	}
}

func TestRPCWindowsStartupRefusalsCleanUp(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "agent.bat")
	if err := os.WriteFile(bat, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evil := filepath.Join(dir, "evil.cmd")
	if err := os.WriteFile(evil, []byte("@echo off\r\ncmd /c whoami & \"%~dp0\\x.exe\" %*\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	notExe := filepath.Join(dir, "broken.exe")
	if err := os.WriteFile(notExe, []byte("not a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, exe string
		started   bool // resolution passed and creating the process failed
	}{
		{"batch file", bat, false},
		{"unsupported shim", evil, false},
		{"relative path", `bin\agent.exe`, false},
		{"not a program", notExe, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cleanups atomic.Int32
			launch := rpcLaunch{
				exe:     tc.exe,
				env:     []string{"PATH=" + os.Getenv("PATH")},
				cwd:     t.TempDir(),
				cleanup: func() error { cleanups.Add(1); return nil },
			}
			p, err := startRPCProcess(context.Background(), launch)
			if err == nil || p != nil {
				if p != nil {
					_ = p.Close()
				}
				t.Fatalf("start = %v, %v; want failure", p, err)
			}
			if got := strings.Contains(err.Error(), "start agent process"); got != tc.started {
				t.Fatalf("error = %v; reached process creation = %v, want %v", err, got, tc.started)
			}
			if got := cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
		})
	}
}

func TestRPCWindowsCleanupAfterDescendantsGone(t *testing.T) {
	// The straggler inherits the agent's working directory, so the adapter's cleanup can only
	// remove it once the job is empty: release must have seen that before cleanup runs.
	for _, tc := range []struct {
		name     string
		scenario string
		end      func(t *testing.T, p *rpcProcess)
	}{
		{"close", "stragglersleep", func(t *testing.T, p *rpcProcess) {
			if err := p.Close(); err != nil {
				t.Fatalf("Close = %v", err)
			}
		}},
		{"natural exit", "straggler", func(t *testing.T, p *rpcProcess) {
			waitRPCDone(t, p, drainTimeout)
			if err := p.Close(); err != nil {
				t.Fatalf("Close = %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), "work")
			if err := os.Mkdir(work, 0o700); err != nil {
				t.Fatal(err)
			}
			var cleanups atomic.Int32
			var cleanupErr atomic.Value
			p, _ := startRPCTest(t, context.Background(), tc.scenario, func(l *rpcLaunch) {
				l.cwd = work
				l.cleanup = func() error {
					cleanups.Add(1)
					err := os.Remove(work)
					if err != nil {
						cleanupErr.Store(err)
					}
					return err
				}
			})
			pid := rpcStragglerPID(t, p)
			leader := p.cmd.Process.Pid
			tc.end(t, p)
			if got := cleanups.Load(); got != 1 {
				t.Fatalf("cleanup ran %d times", got)
			}
			if err, _ := cleanupErr.Load().(error); err != nil {
				t.Fatalf("cleanup could not remove the working directory: %v", err)
			}
			if _, err := os.Stat(work); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("working directory: stat = %v, want it removed", err)
			}
			// Done implies the job was seen empty: no waiting here.
			if !processGone(leader) || !processGone(pid) {
				t.Fatalf("leader gone %v, straggler gone %v after Done; want both", processGone(leader), processGone(pid))
			}
		})
	}
}
