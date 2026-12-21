//go:build !windows

package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// testMCPExe is an absolute MCP server path that is never started: Claude is a fake.
const testMCPExe = "/opt/fazai/bin/fazai"

// loadFakeSidecar has nothing to load on POSIX: fake agents are shell scripts that put their
// settings in the environment before exec'ing the test binary.
func loadFakeSidecar() {}

// writeFakeAgent writes dir/name, a program that re-executes this test binary with env (KEY=VALUE
// entries) set, whatever environment its parent gave it, and passes its arguments through. The
// agent under test sanitizes the environment, so a fake's scenario cannot travel in it.
func writeFakeAgent(t *testing.T, dir, name string, env []string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			t.Fatalf("fake agent env entry %q is not KEY=VALUE", kv)
		}
		fmt.Fprintf(&b, "%s=%s ", k, shellQuote(v))
	}
	fmt.Fprintf(&b, "exec %s \"$@\"\n", shellQuote(self))
	exe := filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

// processGone reports whether pid has exited and been reaped. A zombie still counts as running.
func processGone(pid int) bool {
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}

// idleChildCommand is a bounded idle process for a fake agent to leave behind.
func idleChildCommand() *exec.Cmd { return exec.Command("sleep", "30") }

// privateRootEnv points the agent's private working directory at root.
func privateRootEnv(root string) []string { return []string{"XDG_RUNTIME_DIR=" + root} }

// checkWorkDir checks Claude's working directory: directly under the runtime root and 0700.
func checkWorkDir(t *testing.T, cwd, root string) {
	t.Helper()
	got, _ := filepath.EvalSymlinks(cwd)
	want, _ := filepath.EvalSymlinks(root)
	if filepath.Dir(got) != want {
		t.Errorf("cwd %q is not under the runtime dir %q", got, want)
	}
	if st, err := os.Stat(cwd); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("cwd stat = %v, %v", st, err)
	}
}
