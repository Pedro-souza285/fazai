//go:build windows

package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// A write to a Codex child that died during startup fails on Windows with ERROR_BROKEN_PIPE, or
// ERROR_NO_DATA while the pipe closes, never with EPIPE. Both must get the doctor hint.
func TestCodexStartupVisibleErrorWindowsBrokenPipe(t *testing.T) {
	for _, code := range []windows.Errno{windows.ERROR_BROKEN_PIPE, windows.ERROR_NO_DATA} {
		sys := os.NewSyscallError("write", code)
		requireStartupExitHint(t, fmt.Sprintf("syscall error %d", uintptr(code)), fmt.Errorf("send Codex startup request: %w", sys), code, sys)
		path := &os.PathError{Op: "write", Path: "|1", Err: code}
		requireStartupExitHint(t, fmt.Sprintf("path error %d", uintptr(code)), fmt.Errorf("send Codex startup request: %w", path), code)
		requireStartupExitHint(t, fmt.Sprintf("bare %d", uintptr(code)), code, code)
		if !isBrokenPipe(code) {
			t.Errorf("isBrokenPipe(%d) = false", uintptr(code))
		}
	}
}

func TestCodexStartupVisibleErrorWindowsNegatives(t *testing.T) {
	pipe := fmt.Errorf("send Codex startup request: %w", os.NewSyscallError("write", windows.ERROR_BROKEN_PIPE))
	noData := fmt.Errorf("send Codex startup request: %w", os.NewSyscallError("write", windows.ERROR_NO_DATA))
	for name, err := range map[string]error{
		"canceled":       errors.Join(context.Canceled, pipe),
		"deadline":       errors.Join(noData, context.DeadlineExceeded),
		"oversize":       errors.Join(errRPCOversize, pipe),
		"invalid":        errors.Join(noData, errRPCInvalid),
		"stdout closed":  errors.Join(errRPCStdoutClosed, pipe),
		"access denied":  fmt.Errorf("send Codex startup request: %w", os.NewSyscallError("write", windows.ERROR_ACCESS_DENIED)),
		"invalid handle": fmt.Errorf("send Codex startup request: %w", os.NewSyscallError("write", windows.ERROR_INVALID_HANDLE)),
		"file not found": &os.PathError{Op: "write", Path: "|1", Err: windows.ERROR_FILE_NOT_FOUND},
		"aborted":        windows.ERROR_OPERATION_ABORTED,
	} {
		requireStartupErrorUnchanged(t, name, err)
	}
	for _, code := range []windows.Errno{windows.ERROR_ACCESS_DENIED, windows.ERROR_INVALID_HANDLE, windows.ERROR_FILE_NOT_FOUND, windows.ERROR_OPERATION_ABORTED} {
		if isBrokenPipe(code) {
			t.Errorf("isBrokenPipe(%d) = true", uintptr(code))
		}
	}
}
