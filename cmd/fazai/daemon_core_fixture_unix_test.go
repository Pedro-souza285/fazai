//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// testFakeHome is an absolute directory in this platform's form for tests that only check how
// run_command and the helpers carry it; nothing is created there.
const testFakeHome = "/home/fake"

// wantShellArgv is the argv run_command must hand the runner for line.
func wantShellArgv(t *testing.T, line string) []string {
	t.Helper()
	return []string{"/bin/sh", "-c", line}
}

// testHelperMode is the TestMain helper mode this process runs, set by the wrapper that started it.
func testHelperMode() string { return os.Getenv("FAZAI_TEST_HELPER") }

// isolateProfile is a no-op here: the tests point XDG_CONFIG_HOME and XDG_STATE_HOME at temp
// dirs themselves and nothing else reads the home directory.
func isolateProfile(*testing.T) {}

// fakeHelperPath is where a helper called name lives in dir.
func fakeHelperPath(dir, name string) string { return filepath.Join(dir, name) }

// writeFakeHelpers writes a /bin/sh wrapper for each helper: it sets the helper's mode and the
// fixture variables and execs self, so the wrapper's PID is the helper's.
func writeFakeHelpers(t *testing.T, self string, env map[string]string, helpers ...fakeHelper) {
	t.Helper()
	if _, _, err := newHelperFixture(env, helpers); err != nil {
		t.Fatal(err)
	}
	for _, h := range helpers {
		var b strings.Builder
		b.WriteString("#!/bin/sh\nFAZAI_TEST_HELPER=" + shellQuote(h.mode))
		for _, k := range fixtureEnvOrder {
			if v, ok := env[k]; ok {
				b.WriteString(" " + k + "=" + shellQuote(v))
			}
		}
		b.WriteString(" exec " + shellQuote(self) + " \"$@\"\n")
		if err := os.WriteFile(h.path, []byte(b.String()), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// shellQuote single-quotes s for /bin/sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// procStat returns the process's start time in clock ticks since boot (field 22 of
// /proc/<pid>/stat) and whether it is a zombie. ok is false when the process is gone (or there is
// no procfs, where a check then proves nothing; the process tests run on Linux and Windows).
func procStat(pid int) (start string, zombie, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return "", false, false
	}
	f := strings.Fields(s[i+2:]) // state is field 3, so starttime (22) is index 19
	if len(f) < 20 {
		return "", false, false
	}
	return f[19], f[0] == "Z" || f[0] == "X", true
}

// wantPrivateDir fails the test unless path is a real directory only its owner can use.
func wantPrivateDir(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		t.Errorf("%s is %v, want a directory private to its owner", path, info.Mode())
	}
}

// procAlive reports whether the recorded process (pid with that start time) is still running: a
// gone or zombie process, or a pid since reused by another process, is not.
func procAlive(pid int, start string) bool {
	now, zombie, ok := procStat(pid)
	return ok && !zombie && now == start
}

// desktopHelperFixture is what launch_app, open_url and the clipboard tools hand the injected
// runner here: the desktop's own helper programs with exact argv.
func desktopHelperFixture(*testing.T) m2DesktopHelpers {
	return m2DesktopHelpers{
		app:      "firefox.desktop",
		launched: "Launched firefox.",
		clipGet:  "wl-paste",
		argv: [][]string{
			{"gtk-launch", "firefox"},
			{"xdg-open", "https://example.com/a?b=1"},
			{"wl-copy", "--type", "text/plain;charset=utf-8"},
			{"wl-paste", "--no-newline", "--type", "text"},
		},
	}
}
