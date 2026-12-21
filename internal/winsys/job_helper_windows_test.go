package winsys

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The test binary doubles as the helper process: with helperEnv set it runs one bounded, idle
// role and exits, never the tests. Every role ends on its own within helperLife.
const (
	helperEnv  = "FAZAI_WINSYS_HELPER"
	helperLife = 60 * time.Second
)

func TestMain(m *testing.M) {
	if role := os.Getenv(helperEnv); role != "" {
		os.Exit(runHelper(role))
	}
	os.Exit(m.Run())
}

func runHelper(role string) int {
	switch role {
	case "sleep":
		time.Sleep(helperLife)
		return 0
	case "exit":
		return 0
	case "args":
		// Everything after the program name, exactly as the child received it.
		b, err := json.Marshal(os.Args[1:])
		if err != nil {
			return 3
		}
		os.Stdout.Write(b)
		return 0
	case "spawn", "spawn-exit":
		// Start one sleeping descendant and print its pid; "spawn" then idles, "spawn-exit"
		// leaves the descendant behind at once.
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), helperEnv+"=sleep")
		if err := c.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
		fmt.Println(c.Process.Pid)
		if role == "spawn" {
			time.Sleep(helperLife)
		}
		return 0
	case "breakaway":
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), helperEnv+"=exit")
		c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
		if err := c.Start(); err != nil {
			// A job without JOB_OBJECT_LIMIT_BREAKAWAY_OK fails the CreateProcess with
			// ERROR_ACCESS_DENIED; any other failure proves nothing.
			if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
				fmt.Print("denied")
			} else {
				fmt.Printf("failed: %v", err)
			}
			return 0
		}
		_ = c.Wait()
		fmt.Print("escaped")
		return 0
	}
	return 2
}

// helperCmd returns a command running this test binary in role.
func helperCmd(t *testing.T, role string, args ...string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return helperCmdAt(exe, role, args...)
}

func helperCmdAt(exe, role string, args ...string) *exec.Cmd {
	c := exec.Command(exe, args...)
	c.Env = append(os.Environ(), helperEnv+"="+role)
	return c
}

// copyHelper copies the test binary to dir/name, for paths with spaces and fake node.exe files.
func copyHelper(t *testing.T, dir, name string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst := filepath.Join(dir, name)
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, src); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	return dst
}

// startInJob starts c with Start and registers cleanup that ends and reaps it whatever the test
// did: terminate, close, then wait with a bound.
func startInJob(t *testing.T, c *exec.Cmd, mode JobMode) *Process {
	t.Helper()
	p, err := Start(c, mode)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		_ = p.Terminate()
		_ = p.Close()
		reap(t, c)
	})
	return p
}

// reap waits for c once, bounded; repeated calls are harmless.
func reap(t *testing.T, c *exec.Cmd) {
	t.Helper()
	if c.ProcessState != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = c.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Errorf("process %d was not reaped within 10s", c.Process.Pid)
	}
}

// openPid opens a live process by id for waiting and cleanup; t.Cleanup ends and closes it.
func openPid(t *testing.T, pid int) windows.Handle {
	t.Helper()
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	t.Cleanup(func() {
		_ = windows.TerminateProcess(h, 1)
		// Wait, bounded, so no helper outlives the test (a Detached descendant in particular).
		if ev, err := windows.WaitForSingleObject(h, 10_000); err != nil || ev != windows.WAIT_OBJECT_0 {
			t.Errorf("process %d did not exit after TerminateProcess: %#x, %v", pid, ev, err)
		}
		_ = windows.CloseHandle(h)
	})
	return h
}

// exitedWithin reports whether the process behind h exits within d.
func exitedWithin(t *testing.T, h windows.Handle, d time.Duration) bool {
	t.Helper()
	ev, err := windows.WaitForSingleObject(h, uint32(d/time.Millisecond))
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	return ev == windows.WAIT_OBJECT_0
}
