//go:build !windows

package agent

import (
	"errors"
	"syscall"
)

// isBrokenPipe reports a write to a pipe whose reader is gone: the child closed or lost its stdin.
func isBrokenPipe(err error) bool {
	return errors.Is(err, syscall.EPIPE)
}
