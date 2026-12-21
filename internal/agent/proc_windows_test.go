package agent

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// Windows process tests for the Claude session: a .cmd shim is read, never run, the executable
// is found in the child's PATH only, and the Job Object ends every descendant. They start
// bounded fake children (this test binary), so they run on Windows CI, not on a laptop.

// readChildPID waits for the pid the mcpchild scenario records for its idle child.
func readChildPID(t *testing.T, rec string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, err := os.ReadFile(rec + ".child"); err == nil {
			if pid, err := strconv.Atoi(string(b)); err == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake never recorded its child")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// newMustFail starts a session that must be refused. A session that starts anyway is closed
// before the test fails, so no fake outlives it.
func newMustFail(t *testing.T, o Options) error {
	t.Helper()
	s, err := New(context.Background(), o)
	if err == nil {
		_ = s.Close()
		t.Fatalf("New started %s, want a refusal", o.Executable)
	}
	return err
}

// privateWorkDirs lists the fazai-claude-* directories under root, failing on a walk error.
func privateWorkDirs(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != root && strings.HasPrefix(d.Name(), "fazai-claude-") {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return found
}

func TestProcWindowsShimInDirWithSpaces(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fake dir with spaces")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dir, "record.json")
	shim := writeFakeAgentShim(t, dir, "claude", fakeClaudeEnv("basic", rec))
	s, err := New(context.Background(), Options{
		Executable: shim, MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
		ShutdownTimeout: 500 * time.Millisecond, Env: hostileEnv(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, _, err := doTurn(t, s, "hi"); err != nil {
		t.Fatal(err)
	}
	r := readRecord(t, rec)
	// The shim's target received fazai's arguments exactly, MCP JSON quotes included: no
	// cmd.exe parsing in between.
	mcpJSON, err := mcpConfig(testMCPExe, testSocket, testCap)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := argAfter(r.Args, "--mcp-config"); !ok || got != mcpJSON {
		t.Errorf("--mcp-config = %q, want %q", got, mcpJSON)
	}
	if got, ok := argAfter(r.Args, "--append-system-prompt"); !ok || got != systemPrompt {
		t.Errorf("--append-system-prompt was altered (%d bytes, want %d)", len(got), len(systemPrompt))
	}
	if got, ok := argAfter(r.Args, "--tools"); !ok || got != "" {
		t.Errorf("--tools = %q, %v; want an empty argument", got, ok)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	waitGone(t, r.PID)
}

func TestProcWindowsResolvesInChildPathOnly(t *testing.T) {
	bin := t.TempDir()
	rec := filepath.Join(bin, "record.json")
	writeFakeAgentShim(t, bin, "claude", fakeClaudeEnv("basic", rec))

	t.Run("bare name in the child's PATH", func(t *testing.T) {
		env := hostileEnv(t.TempDir())
		env = append(env, "Path="+bin) // a case variant, after PATH: the last one wins
		s, err := New(context.Background(), Options{
			Executable: "claude", MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
			ShutdownTimeout: 500 * time.Millisecond, Env: env,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		if _, _, err := doTurn(t, s, "hi"); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		waitGone(t, readRecord(t, rec).PID)
	})

	t.Run("never the current directory", func(t *testing.T) {
		t.Chdir(bin)
		empty := t.TempDir()
		env := append(hostileEnv(t.TempDir()), "PATH="+empty)
		err := newMustFail(t, Options{
			Executable: "claude", MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
			Env: env,
		})
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("New = %v, want not found: the current directory must not be searched", err)
		}
	})

	t.Run("relative path", func(t *testing.T) {
		t.Chdir(filepath.Dir(bin))
		err := newMustFail(t, Options{
			Executable: filepath.Join(filepath.Base(bin), "claude.cmd"), MCPExecutable: testMCPExe,
			Socket: testSocket, SessionCapability: testCap, Env: hostileEnv(t.TempDir()),
		})
		if err == nil || !strings.Contains(err.Error(), "not absolute") {
			t.Fatalf("New = %v, want a relative path refused", err)
		}
	})
}

func TestProcWindowsRefusesUnsupportedPrograms(t *testing.T) {
	dir := t.TempDir()
	bat := filepath.Join(dir, "claude.bat")
	if err := os.WriteFile(bat, []byte("@echo off\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	evil := filepath.Join(dir, "evil.cmd")
	if err := os.WriteFile(evil, []byte("@echo off\r\ncmd /c whoami & \"%~dp0\\x.exe\" %*\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, exe := range []string{bat, evil} {
		run := t.TempDir()
		err := newMustFail(t, Options{
			Executable: exe, MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
			Env: hostileEnv(run),
		})
		if exe == evil && !errors.Is(err, winsys.ErrUnsupportedShim) {
			t.Errorf("%s: err = %v, want ErrUnsupportedShim", filepath.Base(exe), err)
		}
		// Refused before the private working directory exists: nothing is left under the root.
		ents, rerr := os.ReadDir(run)
		if rerr != nil {
			t.Fatalf("read private root: %v", rerr)
		}
		if len(ents) != 0 {
			t.Errorf("%s left %d entries under the private root", filepath.Base(exe), len(ents))
		}
	}
}

func TestProcWindowsJobEndsDescendants(t *testing.T) {
	t.Run("close", func(t *testing.T) {
		s, rec := startSession(t, "mcpchild", nil)
		if _, _, err := doTurn(t, s, "hi"); err != nil {
			t.Fatal(err)
		}
		child := readChildPID(t, rec)
		h := holdJobChild(t, s, child)
		cwd := readRecord(t, rec).Cwd
		requireLiveWorkDir(t, cwd)
		err := s.Close()
		// Checked first, and also when Close failed: it tells a child that outlived the job's
		// end from a directory held by something else.
		requireChildEnded(t, h, child)
		if err != nil {
			t.Errorf("Close = %v", err)
		}
		// Done waits for the job to be seen empty before cleanup: by now every process is
		// gone and the private directory it worked in is removed.
		requireJobCleanedUp(t, rec, child, cwd)
	})
	t.Run("lifetime cancel", func(t *testing.T) {
		exe, rec := newFake(t, "mcpchild")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s, err := New(ctx, Options{
			Executable: exe, MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
			Env: hostileEnv(t.TempDir()),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		child := readChildPID(t, rec)
		h := holdJobChild(t, s, child)
		cwd := readRecord(t, rec).Cwd
		requireLiveWorkDir(t, cwd)
		cancel()
		waitDone(t, s)
		requireChildEnded(t, h, child)
		requireJobCleanedUp(t, rec, child, cwd)
		if err := s.Close(); err != nil {
			t.Fatalf("Close after the lifetime ended = %v", err)
		}
	})
}

// holdJobChild opens the fake's idle child and keeps the handle until the test ends, so its pid
// cannot be reused and its exit can be read from the process object itself. Before anything is
// shut down it requires the child to be running inside the session's own job, next to the fake
// that started it: otherwise ending the job could never end the child.
func holdJobChild(t *testing.T, s *Session, pid int) windows.Handle {
	t.Helper()
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		t.Fatalf("invalid child pid %d", pid)
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		t.Fatalf("open idle child %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(h) })
	ev, err := windows.WaitForSingleObject(h, 0)
	if err != nil || ev != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("idle child %d before shutdown: wait = %#x, %v; want it running", pid, ev, err)
	}
	job := s.group.proc.Job()
	active, err := job.ActiveProcesses()
	if err != nil {
		t.Fatalf("count the session's job: %v", err)
	}
	inJob, err := job.Contains(h)
	if err != nil {
		t.Fatalf("look up idle child %d in the session's job: %v", pid, err)
	}
	t.Logf("before shutdown: leader %d, child %d, active processes %d, child in job %v", s.group.pid, pid, active, inJob)
	if active < 2 || !inJob {
		t.Fatalf("active processes %d, child in job %v; want at least 2 and true", active, inJob)
	}
	return h
}

// requireChildEnded logs and checks, without waiting, that the held child has exited.
func requireChildEnded(t *testing.T, h windows.Handle, pid int) {
	t.Helper()
	ev, err := windows.WaitForSingleObject(h, 0)
	t.Logf("after shutdown: child %d wait = %#x, %v", pid, ev, err)
	if err != nil || ev != windows.WAIT_OBJECT_0 {
		t.Errorf("idle child %d after shutdown: wait = %#x, %v; want it signaled", pid, ev, err)
	}
}

// requireLiveWorkDir checks the fake's recorded working directory before the session ends, so
// the removal checked afterwards cannot pass on an empty, relative or never-created path.
func requireLiveWorkDir(t *testing.T, cwd string) {
	t.Helper()
	if cwd == "" || !filepath.IsAbs(cwd) {
		t.Fatalf("recorded working directory %q is not an absolute path", cwd)
	}
	st, err := os.Stat(cwd)
	if err != nil || !st.IsDir() {
		t.Fatalf("recorded working directory %s: stat = %v, %v; want an existing directory", cwd, st, err)
	}
}

// requireJobCleanedUp checks the state Done promises once the session is over: the fake and its
// child have exited (no waiting: release saw the job empty) and the private working directory
// is gone.
func requireJobCleanedUp(t *testing.T, rec string, child int, cwd string) {
	t.Helper()
	if pid := readRecord(t, rec).PID; !processGone(pid) {
		t.Errorf("the fake claude %d is still running after Done", pid)
	}
	if !processGone(child) {
		t.Errorf("the idle child %d is still running after Done", child)
	}
	if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("private working directory %s: stat = %v, want it removed", cwd, err)
	}
}

func TestProcWindowsPrivateDirRemovedOnStartFailure(t *testing.T) {
	// The executable resolves (an .exe that is not a program), the private directory is made,
	// then creating the process fails: the directory must not be left behind.
	dir := t.TempDir()
	notExe := filepath.Join(dir, "claude.exe")
	if err := os.WriteFile(notExe, []byte("not a program"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := t.TempDir()
	err := newMustFail(t, Options{
		Executable: notExe, MCPExecutable: testMCPExe, Socket: testSocket, SessionCapability: testCap,
		Env: hostileEnv(run),
	})
	// Resolution accepted the .exe: the refusal must come from creating the process, after
	// the private directory was made.
	if !strings.Contains(err.Error(), "start Claude") {
		t.Fatalf("New = %v, want a failure to start Claude", err)
	}
	if left := privateWorkDirs(t, run); len(left) != 0 {
		t.Fatalf("private working directories left behind: %v", left)
	}
}
