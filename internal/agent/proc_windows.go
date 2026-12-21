package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// procGroup is an agent child and everything it starts: on Windows a Contained Job Object.
// winsys.Start creates the child suspended and resumes it only once it is in the job, so
// nothing it starts runs outside it, and closing the job ends whatever is left. Waiting and
// terminating go through handles fazai holds, never a pid that could be reused.
type procGroup struct {
	pid  int
	proc *winsys.Process
}

// agentCommand builds the command for an agent CLI through resolveAgentCommand, the resolver
// every Windows agent launch shares: name (or fallback) is an absolute path or a bare name
// looked up in the PATH of env, the environment the agent runs with, never the current
// directory. An npm .cmd shim is read once, there, and becomes its target's argv prefix, so
// cmd.exe never parses fazai's arguments; an absolute .exe comes back unchanged.
func agentCommand(name, fallback string, args, env []string) (*exec.Cmd, error) {
	prefix, err := resolveAgentCommand(name, fallback, env)
	if err != nil {
		return nil, err
	}
	if len(prefix) == 0 || !filepath.IsAbs(prefix[0]) {
		return nil, errors.New("agent: resolved command has no absolute program")
	}
	argv := make([]string, 0, len(prefix)+len(args))
	argv = append(append(argv, prefix...), args...)
	// A literal Cmd: Path is resolved and absolute, and exec.Command would apply the daemon's
	// PATHEXT to it.
	return &exec.Cmd{Path: prefix[0], Args: argv}, nil
}

// startProcGroup starts cmd inside a new Contained job. On failure winsys.Start has already
// killed and reaped anything it created: the caller must not call cmd.Wait.
func startProcGroup(cmd *exec.Cmd) (*procGroup, error) {
	// No console window: the daemon has none to share and a flashing one would steal focus.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	p, err := winsys.Start(cmd, winsys.Contained)
	if err != nil {
		return nil, err
	}
	return &procGroup{pid: p.Pid(), proc: p}, nil
}

// waitExit blocks until the leader has exited. It does not reap it, and the job stays usable,
// so stragglers can still be ended.
func (g *procGroup) waitExit() error { return g.proc.WaitExit() }

// abandon ends everything after waitExit failed, so the reap cannot hang: the job through its
// handle, and the leader directly if that fails.
func (g *procGroup) abandon(cmd *exec.Cmd, _ error) {
	if g.proc.Terminate() != nil {
		_ = cmd.Process.Kill()
	}
}

// release closes the job after cmd.Wait reaped the leader. A Contained job ends whatever is
// still in it, so an error here means descendants may be running.
func (g *procGroup) release() error {
	if err := g.proc.Close(); err != nil {
		return fmt.Errorf("release the job of agent process %d: %w", g.pid, err)
	}
	return nil
}

// kill terminates the job: the leader and every process it started.
func (g *procGroup) kill() error { return g.proc.Terminate() }

// groupGone reports a kill failure that only means the job was already released.
func groupGone(err error) bool { return errors.Is(err, winsys.ErrClosed) }

// closeWriteEnd closes the parent's end of a child's stdin on a goroutine of its own and then
// done. Anonymous pipes are synchronous on Windows and Close waits for a write still in flight:
// that write is bounded by armWriteTimeout, a kill ends the child before closing, and once the
// child has exited the write fails on the broken pipe, so the goroutine always finishes.
func closeWriteEnd(f *os.File, done chan struct{}) {
	go func() {
		_ = f.Close()
		close(done)
	}()
}
