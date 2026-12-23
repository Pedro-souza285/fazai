package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// These tests start real processes: they run on Windows CI, never on the laptop. The test binary
// doubles as the helper: with helperRoleEnv set it plays one bounded role and exits, never the
// tests. Every role ends on its own within helperLife, every Run is bound by a context deadline,
// and every descendant a test learns of is opened by handle while it is alive and terminated in
// cleanup, so a leak can neither outlive the test nor reach a recycled pid.
const (
	helperRoleEnv = "FAZAI_TOOLS_HELPER"
	helperLife    = 60 * time.Second
)

func TestMain(m *testing.M) {
	if role := os.Getenv(helperRoleEnv); role != "" {
		os.Exit(runHelperRole(role))
	}
	os.Exit(m.Run())
}

func runHelperRole(role string) int {
	switch role {
	case "args":
		b, err := json.Marshal(os.Args[1:])
		if err != nil {
			return 9
		}
		os.Stdout.Write(b)
		return 0
	case "env":
		b, err := json.Marshal(os.Environ())
		if err != nil {
			return 9
		}
		os.Stdout.Write(b)
		return 0
	case "exit3":
		fmt.Print("out")
		fmt.Fprint(os.Stderr, "err")
		return 3
	case "flood":
		os.Stdout.Write([]byte(strings.Repeat("0123456789\n", 500)))
		fmt.Fprint(os.Stderr, "done")
		return 0
	case "cat":
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			return 9
		}
		return 0
	case "sleep":
		time.Sleep(helperLife)
		return 0
	case "cwd":
		wd, err := os.Getwd()
		if err != nil {
			return 9
		}
		fmt.Print(wd)
		return 0
	case "spawn-wait", "spawn-exit":
		// Start one idle descendant that inherits our stdout and stderr, record its pid in
		// os.Args[1] atomically, then idle ("spawn-wait") or exit once the test has opened the
		// descendant and created os.Args[1]+".go" ("spawn-exit").
		if len(os.Args) < 2 {
			return 9
		}
		pidFile := os.Args[1]
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), helperRoleEnv+"=sleep")
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 9
		}
		// Until the pid is on disk the test cannot reach the descendant: if recording it fails,
		// end and reap the descendant here, so a failed helper leaves nothing behind, also when
		// it runs Detached and its job would not end it.
		record := func() error {
			if err := os.WriteFile(pidFile+".tmp", []byte(strconv.Itoa(c.Process.Pid)), 0o600); err != nil {
				return err
			}
			return os.Rename(pidFile+".tmp", pidFile)
		}
		if err := record(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			_ = c.Process.Kill()
			_ = c.Wait()
			return 9
		}
		fmt.Println("started")
		if role == "spawn-wait" {
			time.Sleep(helperLife)
			return 0
		}
		for end := time.Now().Add(helperLife); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(pidFile + ".go"); err == nil {
				return 0
			}
		}
		return 0
	}
	return 2
}

// winCtx bounds every real Run: a hung test fails by itself.
func winCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func helperExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

// helperCmd runs this test binary in role with a minimal environment of its own. A binary built
// with -cover warns on stderr when GOCOVERDIR is unset, which would break the exact stderr
// checks: each helper gets a private, empty coverage directory of its own (helperCoverEnv).
func helperCmd(t *testing.T, dir, role string, args ...string) Cmd {
	t.Helper()
	return Cmd{
		Argv:      append([]string{helperExe(t)}, args...),
		Dir:       dir,
		Env:       []string{helperRoleEnv + "=" + role, "SystemRoot=" + os.Getenv("SystemRoot"), helperCoverEnv(t)},
		MaxOutput: 1 << 16,
	}
}

// helperCoverEnv is GOCOVERDIR=<a fresh temporary directory> for one helper. It is test
// fixture only: sanitizeEnv never passes GOCOVERDIR on to a real command.
func helperCoverEnv(t *testing.T) string {
	t.Helper()
	return "GOCOVERDIR=" + t.TempDir()
}

// openDescendant waits for the helper to record its descendant, opens it by handle while it is
// still alive (the helper keeps it idle), and registers cleanup that ends and closes it.
func openDescendant(t *testing.T, pidFile string) windows.Handle {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(pidFile)
		if err == nil {
			pid, err := strconv.ParseUint(string(b), 10, 32)
			if err != nil || pid == 0 {
				t.Fatalf("bad pid file %q", b)
			}
			h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
			if err != nil {
				t.Fatalf("open descendant %d: %v", pid, err)
			}
			t.Cleanup(func() {
				_ = windows.TerminateProcess(h, 1)
				if ev, err := windows.WaitForSingleObject(h, 10_000); err != nil || ev != windows.WAIT_OBJECT_0 {
					t.Errorf("descendant %d did not exit after TerminateProcess: %#x, %v", pid, ev, err)
				}
				_ = windows.CloseHandle(h)
			})
			return h
		}
		if time.Now().After(deadline) {
			t.Fatalf("no descendant recorded in %s", pidFile)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func exitedWithin(t *testing.T, h windows.Handle, d time.Duration) bool {
	t.Helper()
	ev, err := windows.WaitForSingleObject(h, uint32(d/time.Millisecond))
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	return ev == windows.WAIT_OBJECT_0
}

type runOutcome struct {
	res CmdResult
	err error
}

// runAsync starts the real Run in the background and returns its outcome channel.
func runAsync(t *testing.T, ctx context.Context, c Cmd) <-chan runOutcome {
	t.Helper()
	return runAsyncWith(t, ctx, func(ctx context.Context) (CmdResult, error) { return execRunner{}.Run(ctx, c) })
}

// runAsyncWith starts run in the background. Whatever the test does, even a Fatal, cleanup
// cancels the run and waits, bounded, for it to return: no run outlives its test.
func runAsyncWith(t *testing.T, ctx context.Context, run func(context.Context) (CmdResult, error)) <-chan runOutcome {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan runOutcome, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		res, err := run(ctx)
		done <- runOutcome{res, err}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(15 * time.Second):
			t.Errorf("a background Run did not return within 15s of its cancel")
		}
	})
	return done
}

func await(t *testing.T, done <-chan runOutcome) runOutcome {
	t.Helper()
	select {
	case o := <-done:
		return o
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
		return runOutcome{}
	}
}

func shellCmd(t *testing.T, dir, line string, env ...string) Cmd {
	t.Helper()
	argv, err := shellArgv(line)
	if err != nil {
		t.Fatal(err)
	}
	return Cmd{Argv: argv, Dir: dir, Env: append([]string{"SystemRoot=" + os.Getenv("SystemRoot")}, env...), MaxOutput: 1 << 16, Lifetime: ReapGroup}
}

func crlfTrim(b []byte) string {
	return strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
}

func TestWindowsRunnerOutputAndExitCode(t *testing.T) {
	res, err := execRunner{}.Run(winCtx(t), helperCmd(t, t.TempDir(), "exit3"))
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Stdout) != "out" || string(res.Stderr) != "err" || res.ExitCode != 3 || res.OutputIncomplete {
		t.Fatalf("result %+v", res)
	}
}

// An argv launch never involves cmd.exe: metacharacters reach the program as plain arguments.
func TestWindowsArgvMetacharactersReachTheProgramVerbatim(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	args := []string{"a&b", `"q"`, "x|y", "%PATH%", "^", "a b", `c\"d`, `e\`, "", "& echo pwned > " + marker, "ünï"}
	res, err := execRunner{}.Run(winCtx(t), helperCmd(t, t.TempDir(), "args", args...))
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exit %d err %v stderr %q", res.ExitCode, err, res.Stderr)
	}
	var got []string
	if err := json.Unmarshal(res.Stdout, &got); err != nil {
		t.Fatalf("stdout %q: %v", res.Stdout, err)
	}
	if strings.Join(got, "\x00") != strings.Join(args, "\x00") {
		t.Fatalf("args %q, want %q", got, args)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an argument was run as shell syntax")
	}
}

// The approved line reaches cmd.exe exactly: quoted metacharacters stay literal, escaped ones
// print, pipes and the exit code work, and an undefined variable is left as typed.
func TestWindowsShellLineRunsExactly(t *testing.T) {
	t.Setenv("FAZAI_TEST_SECRET", "leak")
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	res, err := execRunner{}.Run(winCtx(t), shellCmd(t, t.TempDir(), `echo "a&b" ^& [%FAZAI_TEST_SECRET%]& exit /b 2`))
	if err != nil {
		t.Fatal(err)
	}
	if got := crlfTrim(res.Stdout); res.ExitCode != 2 || got != `"a&b" & [%FAZAI_TEST_SECRET%]` {
		t.Fatalf("exit %d stdout %q stderr %q", res.ExitCode, got, res.Stderr)
	}
	res, err = execRunner{}.Run(winCtx(t), shellCmd(t, t.TempDir(), `echo piped| findstr piped`, "Path="+sys))
	if err != nil || res.ExitCode != 0 || crlfTrim(res.Stdout) != "piped" {
		t.Fatalf("pipe: exit %d stdout %q stderr %q err %v", res.ExitCode, res.Stdout, res.Stderr, err)
	}
}

// The child sees exactly Cmd.Env (plus the SYSTEMROOT os/exec adds), never the daemon's.
func TestWindowsRunnerEnvIsExactlyWhatWasPassed(t *testing.T) {
	t.Setenv("FAZAI_TEST_SECRET", "leak")
	c := helperCmd(t, t.TempDir(), "env")
	c.Env = append(c.Env, `Path=C:\nowhere`)
	res, err := execRunner{}.Run(winCtx(t), c)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exit %d err %v stderr %q", res.ExitCode, err, res.Stderr)
	}
	var env []string
	if err := json.Unmarshal(res.Stdout, &env); err != nil {
		t.Fatalf("stdout %q: %v", res.Stdout, err)
	}
	coverDir := ""
	for _, kv := range c.Env {
		if v, ok := strings.CutPrefix(kv, "GOCOVERDIR="); ok {
			coverDir = v
		}
	}
	if coverDir == "" {
		t.Fatal("the helper fixture has no GOCOVERDIR")
	}
	// The fixture's GOCOVERDIR is never what production passes on, in any case.
	if got := sanitizeEnv([]string{"GOCOVERDIR=" + coverDir, "gocoverdir=x", `Path=C:\p`}); strings.Join(got, ",") != `Path=C:\p` {
		t.Fatalf("sanitized env %q", got)
	}
	want := map[string]string{
		"GOCOVERDIR":  coverDir,
		helperRoleEnv: "env",
		"SYSTEMROOT":  os.Getenv("SystemRoot"),
		"PATH":        `C:\nowhere`,
	}
	got := map[string]string{}
	for _, kv := range env {
		// Per-drive working directories ("=C:=C:\x") start with '=': Windows adds them itself.
		if strings.HasPrefix(kv, "=") {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		key := strings.ToUpper(k)
		if !ok {
			t.Fatalf("malformed entry %q in %q", kv, env)
		}
		if _, dup := got[key]; dup {
			t.Fatalf("variable %s passed twice in %q", key, env)
		}
		got[key] = v
	}
	if len(got) != len(want) {
		t.Fatalf("env %q, want exactly %q", env, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s = %q, want %q (env %q)", k, got[k], v, env)
		}
	}
}

func TestWindowsRunnerOutputBoundedAndStdin(t *testing.T) {
	c := helperCmd(t, t.TempDir(), "flood")
	c.MaxOutput = 100
	res, err := execRunner{}.Run(winCtx(t), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stdout) != 100 || res.StdoutDropped != 5500-100 || string(res.Stderr) != "done" || res.StderrDropped != 0 {
		t.Fatalf("stdout %d dropped %d stderr %q", len(res.Stdout), res.StdoutDropped, res.Stderr)
	}
	c = helperCmd(t, t.TempDir(), "cat")
	c.Stdin = []byte("hello")
	res, err = execRunner{}.Run(winCtx(t), c)
	if err != nil || string(res.Stdout) != "hello" {
		t.Fatalf("stdout %q err %v", res.Stdout, err)
	}
	// No stdin means the NUL device: cat ends at once.
	c.Stdin = nil
	res, err = execRunner{}.Run(winCtx(t), c)
	if err != nil || len(res.Stdout) != 0 {
		t.Fatalf("stdout %q err %v", res.Stdout, err)
	}
}

// Bare names resolve in the PATH of Cmd.Env whatever its case, never in the working directory
// or the daemon's PATH; batch files are never run.
func TestWindowsRunnerResolution(t *testing.T) {
	bin := t.TempDir()
	exe := filepath.Join(bin, "fazai-helper.exe")
	copyFile(t, helperExe(t), exe)
	c := helperCmd(t, t.TempDir(), "exit3")
	c.Argv = []string{"fazai-helper"}
	c.Env = append(c.Env, "pAtH="+bin)
	if res, err := (execRunner{}).Run(winCtx(t), c); err != nil || res.ExitCode != 3 {
		t.Fatalf("exit %d err %v", res.ExitCode, err)
	}

	// The same program in the working directory only: not found.
	c = helperCmd(t, bin, "exit3")
	c.Argv = []string{"fazai-helper"}
	t.Setenv("PATH", bin+";"+os.Getenv("PATH"))
	if _, err := (execRunner{}).Run(winCtx(t), c); err == nil || !strings.Contains(err.Error(), "start fazai-helper") {
		t.Fatalf("err %v, want not found", err)
	}
	// A relative path is refused, not resolved against the working directory.
	c.Argv = []string{`.\fazai-helper.exe`}
	if _, err := (execRunner{}).Run(winCtx(t), c); err == nil {
		t.Fatal("a relative program path was started")
	}

	// A .cmd that is not a package shim, and any .bat, are refused without running.
	marker := filepath.Join(t.TempDir(), "ran")
	script := "@echo off\r\necho pwned > \"" + marker + "\"\r\n"
	for _, name := range []string{"fazai-batch.cmd", "fazai-batch.bat"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, argv0 := range []string{"fazai-batch", filepath.Join(bin, "fazai-batch.cmd"), filepath.Join(bin, "fazai-batch.bat")} {
		c := helperCmd(t, t.TempDir(), "exit3")
		c.Argv = []string{argv0}
		c.Env = append(c.Env, "Path="+bin)
		if _, err := (execRunner{}).Run(winCtx(t), c); err == nil {
			t.Fatalf("%s was started", argv0)
		}
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a batch file ran")
	}
	c = helperCmd(t, t.TempDir(), "exit3")
	c.Argv = []string{"fazai-batch"}
	c.Env = append(c.Env, "Path="+bin)
	if _, err := (execRunner{}).Run(winCtx(t), c); !errors.Is(err, winsys.ErrUnsupportedShim) {
		t.Fatalf("err %v, want ErrUnsupportedShim", err)
	}
	if _, err := (execRunner{}).Run(winCtx(t), Cmd{Argv: []string{"fazai-no-such-binary"}}); err == nil ||
		!strings.Contains(err.Error(), "start fazai-no-such-binary") {
		t.Fatalf("err %v", err)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsRunnerPreCanceled(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	ctx, cancel := context.WithCancel(winCtx(t))
	cancel()
	if _, err := (execRunner{}).Run(ctx, shellCmd(t, t.TempDir(), `echo x > "`+marker+`"`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the command ran although the context was already canceled")
	}
}

// A timeout ends the leader and the descendant it started: the job, not the leader alone.
func TestWindowsTimeoutEndsTheDescendants(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithTimeout(winCtx(t), 3*time.Second)
	defer cancel()
	c := helperCmd(t, dir, "spawn-wait", pidFile)
	c.Lifetime = ReapGroup
	done := runAsync(t, ctx, c)
	h := openDescendant(t, pidFile)
	o := await(t, done)
	if !errors.Is(o.err, context.DeadlineExceeded) || o.res.ExitCode != -1 {
		t.Fatalf("err %v exit %d, want the deadline", o.err, o.res.ExitCode)
	}
	if !strings.Contains(string(o.res.Stdout), "started") {
		t.Fatalf("partial output lost: %q", o.res.Stdout)
	}
	if !exitedWithin(t, h, 5*time.Second) {
		t.Fatal("the descendant outlived the timeout")
	}
}

func TestWindowsCancelEndsTheDescendants(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(winCtx(t))
	defer cancel()
	done := runAsync(t, ctx, helperCmd(t, dir, "spawn-wait", pidFile))
	h := openDescendant(t, pidFile)
	cancel()
	o := await(t, done)
	if !errors.Is(o.err, context.Canceled) || o.res.ExitCode != -1 {
		t.Fatalf("err %v exit %d, want Canceled", o.err, o.res.ExitCode)
	}
	if !exitedWithin(t, h, 5*time.Second) {
		t.Fatal("the descendant outlived the cancel")
	}
}

// ReapGroup ends what the command left behind as soon as it exits, so the output closes at once.
func TestWindowsReapGroupEndsLeftovers(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	c := helperCmd(t, dir, "spawn-exit", pidFile)
	c.Lifetime = ReapGroup
	done := runAsync(t, winCtx(t), c)
	h := openDescendant(t, pidFile)
	start := time.Now()
	release(t, pidFile)
	o := await(t, done)
	if o.err != nil || o.res.ExitCode != 0 || o.res.OutputIncomplete {
		t.Fatalf("result %+v err %v", o.res, o.err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("took %s: the leftover held the output open", el)
	}
	if !exitedWithin(t, h, 5*time.Second) {
		t.Fatal("the leftover outlived the command")
	}
}

// Without ReapGroup a leftover that holds the output open makes it incomplete, which is reported,
// and the Contained job still ends it once the command is reaped: no orphan on Windows.
func TestWindowsContainedJobLeavesNoOrphan(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	done := runAsync(t, winCtx(t), helperCmd(t, dir, "spawn-exit", pidFile))
	h := openDescendant(t, pidFile)
	release(t, pidFile)
	o := await(t, done)
	if o.err != nil || o.res.ExitCode != 0 || !o.res.OutputIncomplete {
		t.Fatalf("result %+v err %v, want exit 0 with incomplete output", o.res, o.err)
	}
	if !exitedWithin(t, h, 5*time.Second) {
		t.Fatal("a Contained command left an orphan")
	}
}

// Only an explicitly detached command leaves what it launched running, and holds no pipe of ours.
func TestWindowsDetachedLeavesTheLaunchedProgram(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	c := helperCmd(t, dir, "spawn-exit", pidFile)
	c.Lifetime = Detached
	done := runAsync(t, winCtx(t), c)
	h := openDescendant(t, pidFile)
	start := time.Now()
	release(t, pidFile)
	o := await(t, done)
	if o.err != nil || o.res.ExitCode != 0 || o.res.OutputIncomplete || len(o.res.Stdout) != 0 || len(o.res.Stderr) != 0 {
		t.Fatalf("result %+v err %v", o.res, o.err)
	}
	if el := time.Since(start); el > 3*time.Second {
		t.Fatalf("took %s: a detached helper waited on its child", el)
	}
	if exitedWithin(t, h, 500*time.Millisecond) {
		t.Fatal("the detached helper's program was ended")
	}
}

// A detached command is still ended, with what it started, when ctx ends while it runs.
func TestWindowsDetachedCancelEndsTheJob(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(winCtx(t))
	defer cancel()
	c := helperCmd(t, dir, "spawn-wait", pidFile)
	c.Lifetime = Detached
	done := runAsync(t, ctx, c)
	h := openDescendant(t, pidFile)
	cancel()
	if o := await(t, done); !errors.Is(o.err, context.Canceled) {
		t.Fatalf("err %v, want Canceled", o.err)
	}
	if !exitedWithin(t, h, 5*time.Second) {
		t.Fatal("the descendant outlived the cancel")
	}
}

// release lets a "spawn-exit" helper exit once its descendant is open.
func release(t *testing.T, pidFile string) {
	t.Helper()
	if err := os.WriteFile(pidFile+".go", nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The tool end to end: prepare shows the line, the approved Run executes exactly it through the
// system cmd.exe with the sanitized environment, and a timeout ends it with its descendants.
func TestWindowsRunCommandRealRunner(t *testing.T) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	r, err := New(Dependencies{Exec: Exec{Dir: t.TempDir(), Environ: func() []string {
		return []string{"Path=" + sys, "SystemRoot=" + os.Getenv("SystemRoot"), "FAZAI_TEST_SECRET=leak", "Github_Token=t"}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	line := `echo "a&b" ^& [%FAZAI_TEST_SECRET%][%GITHUB_TOKEN%]& echo oops 1>&2 & exit /b 2`
	p, err := r.Prepare(winCtx(t), "run_command", json.RawMessage(jsonArgs(t, map[string]any{"command": line})))
	if err != nil {
		t.Fatal(err)
	}
	if !p.MandatoryApproval || !strings.HasPrefix(p.Step.Detail, line+"\n") {
		t.Fatalf("prepared %+v", p)
	}
	res, err := p.Run(winCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	txt := strings.ReplaceAll(resText(t, res), "\r\n", "\n")
	if !res.IsError || !strings.HasPrefix(txt, "Exit code 2.\n") ||
		!strings.Contains(txt, `"a&b" & [%FAZAI_TEST_SECRET%][%GITHUB_TOKEN%]`) || !strings.Contains(txt, "--- stderr ---\noops") {
		t.Fatalf("result %q (error=%v)", txt, res.IsError)
	}
}

func TestWindowsRunCommandRealTimeout(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	helper := helperExe(t)
	r, err := New(Dependencies{Exec: Exec{Dir: dir, Environ: func() []string {
		return []string{"SystemRoot=" + os.Getenv("SystemRoot")}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	// The role variable is set by the line itself: the sanitized environment drops FAZAI_*.
	// So is the helper's GOCOVERDIR (see helperCmd).
	line := `set "` + helperCoverEnv(t) + `"& set ` + helperRoleEnv + `=spawn-wait& "` + helper + `" "` + pidFile + `"`
	p, err := r.Prepare(winCtx(t), "run_command", json.RawMessage(jsonArgs(t, map[string]any{"command": line, "timeout_seconds": 3})))
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		txt string
		err error
	}
	done := make(chan outcome, 1)
	ctx := winCtx(t)
	go func() {
		// No t.Fatal off the test goroutine: the text is checked below.
		res, err := p.Run(ctx)
		txt := ""
		if len(res.Content) > 0 {
			txt = res.Content[0].Text
		}
		done <- outcome{txt, err}
	}()
	h := openDescendant(t, pidFile)
	var o outcome
	select {
	case o = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
	}
	if o.err != nil || !strings.HasPrefix(o.txt, "Timed out after 3s and was killed.\n") {
		t.Fatalf("result %q err %v", o.txt, o.err)
	}
	if !exitedWithin(t, h, 5*time.Second) {
		t.Fatal("the descendant outlived the timeout")
	}
}

// The helper runs in Cmd.Dir, and so do the descendants it starts: they are what holds a working
// directory open after TerminateJobObject returns.
func TestWindowsHelperInheritsTheWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	res, err := RunProcess(winCtx(t), helperCmd(t, dir, "cwd"))
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("exit %d err %v stderr %q", res.ExitCode, err, res.Stderr)
	}
	want, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.Stat(string(res.Stdout))
	if err != nil || !os.SameFile(want, got) {
		t.Fatalf("helper ran in %q, want %q (%v)", res.Stdout, dir, err)
	}
}

// cwdRun is a command whose descendant idles in a working directory of its own; the pid file
// lives elsewhere, so that directory holds nothing of the test's.
func cwdRun(t *testing.T, role string) (c Cmd, dir, pidFile string) {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "cwd")
	if err != nil {
		t.Fatal(err)
	}
	pidFile = filepath.Join(t.TempDir(), "pid")
	return helperCmd(t, dir, role, pidFile), dir, pidFile
}

// Once Run returns, nothing of a managed command still runs in its working directory: the caller
// removes it at once, with no wait or retry. TerminateJobObject alone is asynchronous, so this
// needs the drain before the job is closed.
func TestWindowsExitLetsTheCallerRemoveTheDirectoryAtOnce(t *testing.T) {
	for name, lifetime := range map[string]Lifetime{"reap": ReapGroup, "keep": KeepGroup} {
		t.Run(name, func(t *testing.T) {
			c, dir, pidFile := cwdRun(t, "spawn-exit")
			c.Lifetime = lifetime
			done := runAsync(t, winCtx(t), c)
			h := openDescendant(t, pidFile)
			release(t, pidFile)
			if o := await(t, done); o.err != nil || o.res.ExitCode != 0 {
				t.Fatalf("result %+v err %v", o.res, o.err)
			}
			if err := os.Remove(dir); err != nil {
				t.Fatalf("remove the working directory right after Run: %v", err)
			}
			if !exitedWithin(t, h, 0) {
				t.Fatal("the descendant was still running when Run returned")
			}
		})
	}
}

// A cancel ends a Contained command and an explicitly terminated Detached one completely before
// Run returns, so their working directory can be removed at once too.
func TestWindowsCancelLetsTheCallerRemoveTheDirectoryAtOnce(t *testing.T) {
	for name, lifetime := range map[string]Lifetime{"contained": ReapGroup, "detached": Detached} {
		t.Run(name, func(t *testing.T) {
			c, dir, pidFile := cwdRun(t, "spawn-wait")
			c.Lifetime = lifetime
			ctx, cancel := context.WithCancel(winCtx(t))
			defer cancel()
			done := runAsync(t, ctx, c)
			h := openDescendant(t, pidFile)
			cancel()
			if o := await(t, done); !errors.Is(o.err, context.Canceled) {
				t.Fatalf("err %v, want Canceled", o.err)
			}
			if err := os.Remove(dir); err != nil {
				t.Fatalf("remove the working directory right after a cancel: %v", err)
			}
			if !exitedWithin(t, h, 0) {
				t.Fatal("the descendant was still running when Run returned")
			}
		})
	}
}

// countingDrain returns a jobDrain that counts its calls and answers with fn, or with the real
// drain when fn is nil. The count is atomic: Run calls it on its own goroutine.
func countingDrain(fn jobDrain) (jobDrain, *atomic.Int32) {
	if fn == nil {
		fn = drainJob
	}
	calls := new(atomic.Int32)
	return func(p *winsys.Process) (bool, error) {
		calls.Add(1)
		return fn(p)
	}, calls
}

// runWith runs c through runProcessWithDrain, in the background.
func runWith(t *testing.T, ctx context.Context, c Cmd, drain jobDrain) <-chan runOutcome {
	t.Helper()
	return runAsyncWith(t, ctx, func(ctx context.Context) (CmdResult, error) {
		if err := ctx.Err(); err != nil {
			return CmdResult{}, err
		}
		return runProcessWithDrain(ctx, c, drain)
	})
}

// Contained jobs are always drained, a Detached one only when it was terminated: the program a
// detached helper launched is retained, and its job is never drained or terminated.
func TestWindowsDrainOnlyWhereTheJobIsEnded(t *testing.T) {
	drain, calls := countingDrain(nil)
	if o := await(t, runWith(t, winCtx(t), helperCmd(t, t.TempDir(), "exit3"), drain)); o.err != nil || calls.Load() != 1 {
		t.Fatalf("contained: err %v, %d drains", o.err, calls.Load())
	}

	drain, calls = countingDrain(nil)
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	c := helperCmd(t, dir, "spawn-exit", pidFile)
	c.Lifetime = Detached
	done := runWith(t, winCtx(t), c, drain)
	h := openDescendant(t, pidFile)
	release(t, pidFile)
	if o := await(t, done); o.err != nil || o.res.ExitCode != 0 {
		t.Fatalf("detached: result %+v err %v", o.res, o.err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("a detached command that exited was drained %d times", n)
	}
	if exitedWithin(t, h, 500*time.Millisecond) {
		t.Fatal("the detached helper's program was ended")
	}

	drain, calls = countingDrain(nil)
	dir = t.TempDir()
	pidFile = filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(winCtx(t))
	defer cancel()
	c = helperCmd(t, dir, "spawn-wait", pidFile)
	c.Lifetime = Detached
	done = runWith(t, ctx, c, drain)
	h = openDescendant(t, pidFile)
	cancel()
	if o := await(t, done); !errors.Is(o.err, context.Canceled) || calls.Load() != 1 {
		t.Fatalf("detached cancel: err %v, %d drains", o.err, calls.Load())
	}
	if !exitedWithin(t, h, 0) {
		t.Fatal("a terminated detached job still ran a process after Run returned")
	}
}

// A job that cannot be seen empty, or whose termination failed, is never reported as stopped:
// it is a GroupKillError, also joined with a cancel, and Run still returns with the output.
func TestWindowsDrainFailureIsAGroupKillError(t *testing.T) {
	termErr := errors.New("terminate job: access denied")
	for _, tc := range []struct {
		name    string
		drained bool
		err     error
		want    error
	}{
		{"not drained", false, nil, winsys.ErrJobNotDrained},
		{"timed out", false, fmt.Errorf("%w: 1 still running after 2s", winsys.ErrJobNotDrained), winsys.ErrJobNotDrained},
		{"terminate failed", true, termErr, termErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drain, calls := countingDrain(func(*winsys.Process) (bool, error) { return tc.drained, tc.err })
			o := await(t, runWith(t, winCtx(t), helperCmd(t, t.TempDir(), "exit3"), drain))
			var ke *GroupKillError
			if !errors.As(o.err, &ke) || !errors.Is(o.err, tc.want) || calls.Load() != 1 {
				t.Fatalf("err %v (%d drains), want a GroupKillError with %v", o.err, calls.Load(), tc.want)
			}
			if string(o.res.Stdout) != "out" {
				t.Fatalf("output lost: %q", o.res.Stdout)
			}

			// Joined with a cancel: both are kept.
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pid")
			ctx, cancel := context.WithCancel(winCtx(t))
			defer cancel()
			done := runWith(t, ctx, helperCmd(t, dir, "spawn-wait", pidFile), drain)
			openDescendant(t, pidFile)
			cancel()
			o = await(t, done)
			if !errors.Is(o.err, context.Canceled) || !errors.As(o.err, &ke) || !errors.Is(o.err, tc.want) {
				t.Fatalf("cancel: err %v, want Canceled joined with a GroupKillError", o.err)
			}
		})
	}
}
