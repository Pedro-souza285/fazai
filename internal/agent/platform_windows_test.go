package agent

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// testMCPExe is an absolute MCP server path that is never started: Claude is a fake.
const testMCPExe = `C:\fazai-test\bin\fazai.exe`

// fakeSidecarSuffix names the file next to a fake agent's executable that holds the environment
// it runs with: Windows has no shell script to bake it into.
const fakeSidecarSuffix = ".fazai-fake-env"

// loadFakeSidecar applies the sidecar of the executable this process was started as, if any.
// Only fake agents written by writeFakeAgent have one; the test binary go test runs has none.
func loadFakeSidecar() {
	self, err := os.Executable()
	if err != nil {
		return
	}
	f, err := os.Open(self + fakeSidecarSuffix)
	if err != nil {
		return
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		os.Exit(3)
	}
	var env []string
	if err := json.Unmarshal(b, &env); err != nil {
		os.Exit(3)
	}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			os.Exit(3)
		}
		if err := os.Setenv(k, v); err != nil {
			os.Exit(3)
		}
	}
}

// writeFakeAgent writes dir\name.exe, this test binary under another name (a hard link, or a
// copy where linking fails), and its sidecar holding env (KEY=VALUE entries), which TestMain
// applies before anything else, whatever environment the parent gave it. The agent under test
// sanitizes the environment, so a fake's scenario cannot travel in it.
func writeFakeAgent(t *testing.T, dir, name string, env []string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			t.Fatalf("fake agent env entry %q is not KEY=VALUE", kv)
		}
	}
	exe := filepath.Join(dir, name+".exe")
	if err := os.Link(self, exe); err != nil {
		if err := copyFile(self, exe); err != nil {
			t.Fatal(err)
		}
	}
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe+fakeSidecarSuffix, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return exe
}

// writeFakeAgentShim writes the fake agent as dir\bin\name.exe behind an npm-style direct
// cmd-shim dir\name.cmd, the layout npm uses for native programs. Resolution must read the shim
// and start the .exe; cmd.exe never runs.
func writeFakeAgentShim(t *testing.T, dir, name string, env []string) string {
	t.Helper()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFakeAgent(t, bin, name, env)
	shim := filepath.Join(dir, name+".cmd")
	body := "@ECHO off\r\nGOTO start\r\n:find_dp0\r\nSET dp0=%~dp0\r\nEXIT /b\r\n:start\r\n" +
		"SETLOCAL\r\nCALL :find_dp0\r\n\"%dp0%\\bin\\" + name + ".exe\"   %*\r\n"
	if err := os.WriteFile(shim, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return shim
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// processGone reports whether pid has exited, through rpcProcStartTime's checked pid and held
// handle. A pid nobody holds can be reused by an unrelated process, which reads as still
// running, and so does an invalid pid or a failed query: the assertion can only fail
// spuriously, never pass.
func processGone(pid int) bool {
	_, err := rpcProcStartTime(pid)
	return errors.Is(err, os.ErrNotExist)
}

// idleChildCommand is a bounded idle process for a fake agent to leave behind: this test binary
// idling for 30 s (Windows has no sleep program). TestMain checks fakeIdleEnv before anything
// else, so a fake's own sidecar cannot turn the child into another fake.
func idleChildCommand() *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	cmd := exec.Command(self)
	cmd.Env = append(os.Environ(), fakeIdleEnv+"=1")
	return cmd
}

// privateRootEnv points the agent's private directories at root instead of the user's real
// local application data.
func privateRootEnv(root string) []string { return []string{"LOCALAPPDATA=" + root} }

// checkWorkDir checks Claude's working directory: beneath root and private (owned by the user,
// protected DACL, not a reparse point).
func checkWorkDir(t *testing.T, cwd, root string) {
	t.Helper()
	rel, err := filepath.Rel(root, cwd)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		t.Errorf("cwd %q is not beneath %q", cwd, root)
	}
	if err := winsys.VerifyPrivate(cwd); err != nil {
		t.Errorf("cwd %q is not private: %v", cwd, err)
	}
}
