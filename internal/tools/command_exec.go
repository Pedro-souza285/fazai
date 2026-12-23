package tools

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"
)

// drainDelay bounds how long Wait lingers on output pipes that a process outside the command's
// group still holds open after the command itself is gone.
const drainDelay = 500 * time.Millisecond

// execRunner is the real Runner. The checks every platform shares are made here; runProcess
// (procgroup_unix.go, procgroup_windows.go) starts, supervises and reaps the command with the
// platform's process-group mechanism: a POSIX process group or a Windows Job Object.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, c Cmd) (CmdResult, error) {
	if len(c.Argv) == 0 {
		return CmdResult{}, errors.New("empty command")
	}
	if err := ctx.Err(); err != nil {
		return CmdResult{}, err
	}
	return runProcess(ctx, c)
}

// limitBuffer keeps the first max bytes written and counts the rest. Write always succeeds so the
// child never blocks or gets SIGPIPE on a chatty command.
type limitBuffer struct {
	buf     bytes.Buffer
	max     int
	dropped int64
	cut     bool // reading ended before the end of the output
}

// ReadFrom is what os/exec copies a command's pipe with. It notes a read that failed, which is
// how a pipe closed after drainDelay ends: Wait reports that itself only for exit code 0.
func (l *limitBuffer) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(struct{ io.Writer }{l}, r)
	l.cut = l.cut || err != nil
	return n, err
}

func (l *limitBuffer) Write(p []byte) (int, error) {
	room := l.max - l.buf.Len()
	if room < 0 {
		room = 0
	}
	if room > len(p) {
		room = len(p)
	}
	l.buf.Write(p[:room])
	l.dropped += int64(len(p) - room)
	return len(p), nil
}
