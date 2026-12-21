package main

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/nathabonfim59/fazai/internal/winsys"
	"golang.org/x/sys/windows"
)

// testFakeHome is an absolute directory in this platform's form for tests that only check how
// run_command and the helpers carry it; nothing is created there.
const testFakeHome = `C:\Users\fake`

// wantShellArgv is the argv run_command must hand the runner for line: the system's own cmd.exe
// from GetSystemDirectory, exactly as tools' shellArgv builds it.
func wantShellArgv(t *testing.T, line string) []string {
	t.Helper()
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	return []string{filepath.Join(sys, "cmd.exe"), "/d", "/s", "/c", line}
}

// testHelperMode is the TestMain helper mode this process runs. A helper is this test binary
// under the helper's name, so the sidecar next to it decides, before anything else runs; its
// variables are set here because the agent passes none of them to its child.
func testHelperMode() string {
	if exe, err := os.Executable(); err == nil {
		mode, env, ok, ferr := fixtureModeFor(exe)
		if ferr != nil {
			fmt.Fprintln(os.Stderr, "fake helper:", ferr)
			os.Exit(2)
		}
		if ok {
			for k, v := range env {
				if err := os.Setenv(k, v); err != nil {
					fmt.Fprintln(os.Stderr, "fake helper:", err)
					os.Exit(2)
				}
			}
			return mode
		}
	}
	return os.Getenv("FAZAI_TEST_HELPER")
}

// isolateProfile points every per-user folder a core, an agent or a fake CLI child might resolve
// at fresh dirs of this test, so nothing reads or writes the real profile. With LOCALAPPDATA
// unset, stale-session cleanup would fall back to the real known folder. The children inherit
// these from the daemon's environment. The root is a short exclusive dir, not t.TempDir (which
// carries the test name): sockets made under TEMP afterwards must stay within AF_UNIX's 107 bytes.
func isolateProfile(t *testing.T) {
	t.Helper()
	root, err := os.MkdirTemp("", "fzp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove isolated profile: %v", err)
		}
	})
	for _, kv := range []struct{ key, dir string }{
		{"APPDATA", "r"},
		{"LOCALAPPDATA", "l"},
		{"USERPROFILE", "p"},
		{"TEMP", "t"},
		{"TMP", "t"},
	} {
		dir := filepath.Join(root, kv.dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(kv.key, dir)
	}
}

// wantPrivateDir fails the test unless path is a directory, not a reparse point, owned by this
// user (or the system) and with no allow ACE for an untrusted account; winsys.VerifyPrivate
// accepts the user, SYSTEM and Administrators.
func wantPrivateDir(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Errorf("%s is %v, want a directory", path, info.Mode())
	}
	if err := winsys.VerifyPrivate(path); err != nil {
		t.Errorf("%s is not private: %v", path, err)
	}
}

// fakeHelperPath is where a helper called name lives in dir: an .exe, the only thing the agent
// starts on Windows.
func fakeHelperPath(dir, name string) string { return filepath.Join(dir, name+".exe") }

// writeFakeHelpers puts the test binary in place under each helper's name (a hard link, or a copy
// across volumes) and writes the sidecar that gives each name its mode and the fixture variables.
// Nothing is started here; every helper is a regular .exe in the caller's private dir.
func writeFakeHelpers(t *testing.T, self string, env map[string]string, helpers ...fakeHelper) {
	t.Helper()
	dir, fx, err := newHelperFixture(env, helpers)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range helpers {
		if err := linkOrCopy(self, h.path); err != nil {
			t.Fatal(err)
		}
	}
	writeHelperFixture(t, dir, fx)
}

func linkOrCopy(src, dst string) (err error) {
	if os.Link(src, dst) == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("copy test binary: %w", err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return fmt.Errorf("copy test binary: %w", err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("copy test binary: %w", cerr)
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return fmt.Errorf("copy test binary: %w", err)
	}
	return nil
}

// stillActive is what GetExitCodeProcess reports for a process that has not exited (STILL_ACTIVE,
// STATUS_PENDING). A process that exited with 259 itself reads as running, which can only make a
// "nothing outlived shutdown" check fail, never pass wrongly.
const stillActive = 259

// errProcGone means no process has the id: OpenProcess reports ERROR_INVALID_PARAMETER for one.
var errProcGone = errors.New("no such process")

// procOpenErr sorts an OpenProcess failure: only "no such process" proves a process is gone;
// any other failure (access denied, an id out of range for the call) only says it can't be
// queried.
func procOpenErr(err error) error {
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return errProcGone
	}
	return fmt.Errorf("query process: %w", err)
}

// procQuery returns the process's creation time (100 ns units since 1601, as a decimal string)
// and whether it has exited while its process object is still held open, the counterpart of a
// zombie. err is errProcGone when no process has the id, another error when it cannot be queried.
func procQuery(pid int) (start string, exited bool, err error) {
	if pid <= 0 || uint64(pid) > math.MaxUint32 {
		return "", false, fmt.Errorf("query process: pid %d is not a Windows process id", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", false, procOpenErr(err)
	}
	defer windows.CloseHandle(h)
	var created, exitedAt, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exitedAt, &kernel, &user); err != nil {
		return "", false, fmt.Errorf("query process times: %w", err)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return "", false, fmt.Errorf("query process exit code: %w", err)
	}
	ticks := uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
	return strconv.FormatUint(ticks, 10), code != stillActive, nil
}

// procStat is procQuery in the shape the process tests record with: ok is false whenever the
// process cannot be read. Liveness checks use procAlive, which keeps the two failures apart.
func procStat(pid int) (start string, zombie, ok bool) {
	start, exited, err := procQuery(pid)
	return start, exited, err == nil
}

// procAlive reports whether the recorded process (pid with that creation time) is still running.
// Only proof counts as gone: no process with the id, an exited one, or another process with a
// different creation time. A process that cannot be queried reads as alive, so a "nothing
// outlived shutdown" check fails on it rather than passing.
func procAlive(pid int, start string) bool {
	now, exited, err := procQuery(pid)
	switch {
	case errors.Is(err, errProcGone):
		return false
	case err != nil:
		return true
	}
	return !exited && now == start
}

// desktopHelperFixture is what launch_app, open_url and the clipboard tools hand an injected
// runner on Windows: pseudo commands that are not files, so a real runner could never start them
// (tools/helper_windows.go). A Store app ID is used so no lookup of an installed program is made.
func desktopHelperFixture(*testing.T) m2DesktopHelpers {
	const app = "Microsoft.WindowsCalculator_8wekyb3d8bbwe!App"
	return m2DesktopHelpers{
		app:      app,
		launched: "Launched " + app + ".",
		clipGet:  "fazai-win32:clipboard-get",
		argv: [][]string{
			{"fazai-win32:open", `shell:AppsFolder\` + app},
			{"fazai-win32:open", "https://example.com/a?b=1"},
			{"fazai-win32:clipboard-set"},
			{"fazai-win32:clipboard-get"},
		},
	}
}

// The helper's process identity is its creation time: this process is alive with a stable start,
// and the same id with another start is not the recorded process.
func TestProcQueryIdentifiesThisProcess(t *testing.T) {
	start, exited, err := procQuery(os.Getpid())
	if err != nil || exited || start == "" {
		t.Fatalf("procQuery(self) = %q, %v, %v", start, exited, err)
	}
	if again, _, _ := procStat(os.Getpid()); again != start {
		t.Errorf("start changed: %s then %s", start, again)
	}
	if !procAlive(os.Getpid(), start) {
		t.Error("this process reads as gone")
	}
	if procAlive(os.Getpid(), start+"1") {
		t.Error("a different creation time reads as the recorded process")
	}
}

// Only "no such process" proves a process gone; a failure to query never does, and ids that are
// not Windows process ids are errors, not gone.
func TestProcQueryFailuresAreNotGone(t *testing.T) {
	if err := procOpenErr(windows.ERROR_INVALID_PARAMETER); !errors.Is(err, errProcGone) {
		t.Errorf("invalid parameter = %v, want gone", err)
	}
	for _, e := range []error{windows.ERROR_ACCESS_DENIED, windows.ERROR_NOT_ENOUGH_MEMORY} {
		if err := procOpenErr(e); err == nil || errors.Is(err, errProcGone) {
			t.Errorf("%v = %v, want a query failure that is not gone", e, err)
		}
	}
	pids := []int{0, -4}
	if strconv.IntSize == 64 {
		var beyond int64 = math.MaxUint32 + 4
		pids = append(pids, int(beyond))
	}
	for _, pid := range pids {
		if _, _, err := procQuery(pid); err == nil || errors.Is(err, errProcGone) {
			t.Errorf("pid %d: err %v, want a query failure", pid, err)
		}
		if !procAlive(pid, "1") {
			t.Errorf("pid %d that cannot be queried reads as gone", pid)
		}
	}
}
