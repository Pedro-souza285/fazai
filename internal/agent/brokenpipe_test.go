package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
)

const codexStartupExitHint = "Codex exited during startup. Run fazai doctor to check the installation."

// requireStartupExitHint checks that a lost-stdin write during startup gets the doctor hint and
// keeps every wrapped cause visible to errors.Is.
func requireStartupExitHint(t *testing.T, name string, err error, causes ...error) {
	t.Helper()
	got := codexStartupVisibleError(err)
	if got == nil || !strings.HasPrefix(got.Error(), codexStartupExitHint+"\n") {
		t.Errorf("%s: error = %v, want the startup exit hint first", name, got)
		return
	}
	if !strings.Contains(got.Error(), err.Error()) {
		t.Errorf("%s: error = %q, want the original text %q kept", name, got.Error(), err.Error())
	}
	for _, cause := range causes {
		if !errors.Is(got, cause) {
			t.Errorf("%s: error = %v, want errors.Is(%v) preserved", name, got, cause)
		}
	}
}

// requireStartupErrorUnchanged checks that a failure which is not a lost child stays exactly the
// error the caller had, without the installation hint.
func requireStartupErrorUnchanged(t *testing.T, name string, err error) {
	t.Helper()
	got := codexStartupVisibleError(err)
	if got != err {
		t.Errorf("%s: error = %v, want the original error unchanged", name, got)
	}
	if got != nil && strings.Contains(got.Error(), "Codex exited during startup") {
		t.Errorf("%s: error = %q, want no startup exit hint", name, got.Error())
	}
}

func TestCodexStartupVisibleErrorBrokenPipeWrapped(t *testing.T) {
	sys := os.NewSyscallError("write", syscall.EPIPE)
	requireStartupExitHint(t, "syscall error", fmt.Errorf("send Codex startup request: %w", sys), syscall.EPIPE, sys)
	path := &os.PathError{Op: "write", Path: "|1", Err: syscall.EPIPE}
	requireStartupExitHint(t, "path error", fmt.Errorf("send Codex startup request: %w", path), syscall.EPIPE)
}

// Cancellation, protocol and oversize failures win over a broken pipe in the same chain, and
// unrelated codes never get the hint.
func TestCodexStartupVisibleErrorBrokenPipeNegatives(t *testing.T) {
	pipe := fmt.Errorf("send Codex startup request: %w", os.NewSyscallError("write", syscall.EPIPE))
	for name, err := range map[string]error{
		"canceled":          errors.Join(context.Canceled, pipe),
		"deadline":          errors.Join(pipe, context.DeadlineExceeded),
		"oversize":          errors.Join(errRPCOversize, pipe),
		"invalid":           errors.Join(pipe, errRPCInvalid),
		"stdout closed":     errors.Join(errRPCStdoutClosed, pipe),
		"unrelated errno":   fmt.Errorf("send Codex startup request: %w", os.NewSyscallError("write", syscall.EINVAL)),
		"unrelated text":    errors.New("broken pipe"),
		"wrapped unrelated": fmt.Errorf("send Codex startup request: %w", errors.New("write failed")),
	} {
		requireStartupErrorUnchanged(t, name, err)
	}
	requireStartupErrorUnchanged(t, "nil", nil)
}
