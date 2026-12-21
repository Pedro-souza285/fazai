//go:build windows

package agent

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// isBrokenPipe reports a write to a pipe whose reader is gone: the child closed or lost its stdin.
// Windows reports that as ERROR_BROKEN_PIPE, or ERROR_NO_DATA while the pipe is being closed
// (os/exec treats both the same way when copying to a child); syscall.EPIPE is kept for errors
// Go itself synthesizes.
func isBrokenPipe(err error) bool {
	return errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA) || errors.Is(err, syscall.EPIPE)
}
