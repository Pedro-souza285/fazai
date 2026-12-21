package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

var (
	errRPCClosed       = errors.New("agent process is closed")
	errRPCNotReaped    = errors.New("agent process did not exit after being killed")
	errRPCInvalid      = errors.New("agent process sent invalid JSON-RPC")
	errRPCOversize     = errors.New("agent process sent an oversized message")
	errRPCStdoutClosed = errors.New("agent process closed its output while still running")
	errRPCWriteTimeout = errors.New("agent process stopped reading its input and was ended")
)

// rpcEOFExitGrace is how long a process that closed stdout may take to exit naturally before it
// is killed. Closing stdout is how a normal exit looks, so the short grace preserves a racing
// genuine exit status while still bounding a server that closed its stream and stayed alive.
const rpcEOFExitGrace = 500 * time.Millisecond

// rpcLaunch describes one stdio JSON-RPC process. The adapter owns the executable, arguments,
// environment and working directory; cleanup runs at most once, after the process is reaped
// and its group seen empty, or immediately when startup fails. Child stderr is discarded, never
// stored or surfaced.
//
// The one exception: when the group could not be seen empty after the reap (Windows: the job
// still counted processes when winsys Job.Drain gave up, or counting them failed), cleanup
// never runs. Its private tree (working directory, a copied Codex auth.json not yet written
// back) may still be in use, so it is left in place and Close and later errors report
// errCleanupRefused. Only OpenCode's startup stale-session cleaner removes such a tree later;
// a kept Codex tree stays until removed by hand, and a rotated Codex login in it is not
// written back. A failed Terminate or Close of a job that was seen empty does not stop cleanup.
type rpcLaunch struct {
	exe     string
	args    []string
	env     []string
	cwd     string
	cleanup func() error
}

// defaultRPCKillGroup kills the whole process group (the Job Object on Windows).
func defaultRPCKillGroup(g *procGroup) error { return g.kill() }

// rpcKillProcessGroup kills the whole group. A group that is already gone (ESRCH, a released
// job) is expected; any other failure is a structured cause because group members may still be
// running. The caller holds killMu before reapStarted, so the leader is still owned and unreaped
// and can be killed through its Process handle without naming a reusable numeric pid.
func rpcKillProcessGroup(killGroup func(*procGroup) error, g *procGroup, process *os.Process) error {
	pid := process.Pid
	err := killGroup(g)
	if err == nil || groupGone(err) {
		return nil
	}
	cause := fmt.Errorf("signal agent process group %d: %w", pid, err)
	if kerr := process.Kill(); kerr != nil && !errors.Is(kerr, os.ErrProcessDone) {
		cause = errors.Join(cause, fmt.Errorf("kill agent process leader %d: %w", pid, kerr))
	}
	return &tools.GroupKillError{Err: cause}
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// rpcMessage is the provider-neutral framing shared by Codex's versionless app-server messages
// and ACP's JSON-RPC 2.0 messages. The transport does not correlate IDs: requests, responses
// and notifications are handed to the adapter in stdout order.
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcProcess is one warm stdio JSON-RPC process. send, recv, Close, Done and Spent are safe to
// call from different goroutines. recv cancellation never affects the process; a cancelled or
// incomplete write does, because the peer may have received a partial frame.
type rpcProcess struct {
	cmd   *exec.Cmd
	group *procGroup
	stdin *os.File
	// stdinEnd is the only way stdin is closed: once, and bounded on Windows.
	stdinEnd  *stdinCloser
	killGroup func(*procGroup) error // captured at startup; tests inject failures

	cleanup     func() error
	cleanupOnce sync.Once

	inbound    chan rpcMessage
	stop       chan struct{}
	done       chan struct{}
	readerDone chan struct{}
	stopOnce   sync.Once
	writeSem   chan struct{}

	// killMu orders group signals against the reap: after reapStarted the leader's pid may be
	// reused, so nothing may be signalled any more.
	killMu      sync.Mutex
	reapStarted bool

	mu         sync.Mutex
	failErr    error
	killErr    error
	closing    bool
	finished   bool
	exitErr    error
	cleanupErr error
	forced     bool
}

type rpcClosedError struct {
	cause error
}

func (e *rpcClosedError) Error() string {
	s := errRPCClosed.Error()
	if e.cause != nil {
		s += ": " + e.cause.Error()
	}
	return s
}

func (e *rpcClosedError) Unwrap() []error {
	if e.cause == nil {
		return []error{ErrClosed, errRPCClosed}
	}
	return []error{ErrClosed, errRPCClosed, e.cause}
}

// startRPCProcess starts the process. ctx bounds its lifetime: cancelling it kills the whole
// process group. It does not wait for any provider handshake.
func startRPCProcess(ctx context.Context, launch rpcLaunch) (*rpcProcess, error) {
	return startRPCProcessWithKill(ctx, launch, defaultRPCKillGroup)
}

// startRPCProcessWithKill is startRPCProcess with the process-group signal function captured on
// the process, so tests can inject signal failures without a shared global.
func startRPCProcessWithKill(ctx context.Context, launch rpcLaunch, killGroup func(*procGroup) error) (*rpcProcess, error) {
	if killGroup == nil {
		killGroup = defaultRPCKillGroup
	}
	env := launch.env
	p := &rpcProcess{
		killGroup:  killGroup,
		cleanup:    launch.cleanup,
		inbound:    make(chan rpcMessage, inboundBuffer),
		stop:       make(chan struct{}),
		done:       make(chan struct{}),
		readerDone: make(chan struct{}),
		writeSem:   make(chan struct{}, 1),
	}
	startErr := func(err error) (*rpcProcess, error) {
		// Nothing of the agent's ever ran (winsys.Start reaps what it created), so cleanup is
		// not gated here.
		if cerr := p.runCleanup(true); cerr != nil {
			return nil, errors.Join(err, cerr)
		}
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return startErr(err)
	}
	// The adapter must always supply the isolated environment and private working directory;
	// silently falling back to the daemon's environment or cwd would leak configuration.
	if len(env) == 0 {
		return startErr(errors.New("agent launch has no environment"))
	}
	if launch.cwd == "" {
		return startErr(errors.New("agent launch has no working directory"))
	}
	// Resolved in the environment the process runs with. On Windows an absolute .exe (a Codex
	// or OpenCode argv prefix already resolved by its adapter) is used as is; a .cmd shim is
	// read here, never run through cmd.exe.
	cmd, err := agentCommand(launch.exe, "", launch.args, env)
	if err != nil {
		return startErr(err)
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		return startErr(fmt.Errorf("create stdin pipe: %w", err))
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return startErr(fmt.Errorf("create stdout pipe: %w", err))
	}
	if err := ctx.Err(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return startErr(err)
	}

	cmd.Dir = launch.cwd
	cmd.Env = env
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	// Own process group (a Contained Job Object on Windows) so a kill also takes children the
	// server leaves behind.
	group, err := startProcGroup(cmd)
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return startErr(fmt.Errorf("start agent process: %w", err))
	}
	// The child holds its ends; closing ours makes EOF/EPIPE reflect the child's life.
	inR.Close()
	outW.Close()

	p.cmd = cmd
	p.group = group
	p.stdin = inW
	p.stdinEnd = newStdinCloser(inW)

	go p.readLoop(outR)
	go p.waitLoop(outR)
	go func() {
		select {
		case <-ctx.Done():
			// A lifetime already ended by the process itself must not overwrite its clean
			// close with a cancellation cause.
			p.mu.Lock()
			finished := p.finished
			p.mu.Unlock()
			if !finished {
				p.fail(ctx.Err())
			}
		case <-p.done:
		}
	}()
	return p, nil
}

// Done is closed only after the leader is reaped, stragglers are killed, stdout has drained and
// cleanup has run.
func (p *rpcProcess) Done() <-chan struct{} { return p.done }

// Spent reports whether the process can no longer be used.
func (p *rpcProcess) Spent() bool {
	select {
	case <-p.stop:
		return true
	default:
		return false
	}
}

func (p *rpcProcess) signalGroup() {
	p.killMu.Lock()
	defer p.killMu.Unlock()
	if p.reapStarted {
		return
	}
	p.recordKillErr(rpcKillProcessGroup(p.killGroup, p.group, p.cmd.Process))
}

func (p *rpcProcess) recordKillErr(err error) {
	if err == nil {
		return
	}
	p.mu.Lock()
	if p.killErr == nil {
		p.killErr = err
	}
	p.mu.Unlock()
}

func (p *rpcProcess) closeStop() { p.stopOnce.Do(func() { close(p.stop) }) }

func (p *rpcProcess) kill() {
	p.mu.Lock()
	p.forced = true
	p.mu.Unlock()
	p.closeStop()
	p.signalGroup()
	p.stdinEnd.close()
}

// fail records the first cause and kills the process group at once. Adapters call it for
// protocol violations that must not wait for the peer, such as a forbidden tool item.
func (p *rpcProcess) fail(err error) {
	p.mu.Lock()
	if p.failErr == nil {
		p.failErr = err
	}
	p.mu.Unlock()
	p.kill()
}

func (p *rpcProcess) waitReaped() error {
	t := time.NewTimer(reapTimeout)
	defer t.Stop()
	select {
	case <-p.done:
		return nil
	case <-t.C:
		return errRPCNotReaped
	}
}

func (p *rpcProcess) closedErr() error {
	// Let the reaper finish so the exit cause is final; bounded in case a straggler holds it.
	t := time.NewTimer(time.Second)
	select {
	case <-p.done:
	case <-t.C:
	}
	t.Stop()
	p.mu.Lock()
	cause := p.failErr
	closing := p.closing
	exitErr := p.exitErr
	forced := p.forced
	killErr := p.killErr
	p.mu.Unlock()
	if closing {
		cause = nil
	}
	if cause == nil && !forced && exitErr != nil {
		cause = fmt.Errorf("agent process exited with an error: %w", exitErr)
	}
	if killErr != nil {
		// A failed group kill outranks whatever else ended the process: it may still be running.
		if cause == nil {
			cause = killErr
		} else {
			cause = errors.Join(killErr, cause)
		}
	}
	return &rpcClosedError{cause: cause}
}

// runCleanup runs the adapter's cleanup the first time it is called, and only if drained (see
// rpcLaunch); a refusal consumes it too, so a later call never cleans up a tree that may still
// be in use. It returns the recorded cleanup error.
func (p *rpcProcess) runCleanup(drained bool) error {
	p.cleanupOnce.Do(func() {
		if err := gatedCleanup(drained, p.cleanup); err != nil {
			p.mu.Lock()
			p.cleanupErr = fmt.Errorf("clean up agent process: %w", err)
			p.mu.Unlock()
		}
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cleanupErr
}

// waitLoop reaps the leader, kills stragglers of its group before the pid can be reused, lets
// stdout drain messages written before a natural exit, cleans up and only then closes Done.
func (p *rpcProcess) waitLoop(outR *os.File) {
	werr := p.group.waitExit()
	p.killMu.Lock()
	var groupErr error
	if werr == nil {
		// The leader is a zombie or gone but not yet reaped: its pid is still ours.
		groupErr = rpcKillProcessGroup(p.killGroup, p.group, p.cmd.Process)
	}
	p.recordKillErr(groupErr)
	// From here on the pid may be reused: never signal the group again.
	p.reapStarted = true
	p.killMu.Unlock()
	if werr != nil {
		// Ownership of the group is unproven on POSIX (ECHILD or worse), so only the process
		// we still hold a handle on is killed there, never the group id; on Windows the job is
		// still ours and is ended through its handle.
		p.group.abandon(p.cmd, werr)
		p.fail(fmt.Errorf("wait for agent process to exit: %w", werr))
	}
	exitErr := p.cmd.Wait()
	// Releasing waits for the group to be seen empty (Windows: the job, terminated
	// asynchronously). Failing to release may leave descendants running, like a failed group
	// kill; not seeing it empty also refuses the adapter's cleanup below.
	drained, relErr := p.group.release()
	if relErr != nil {
		p.recordKillErr(&tools.GroupKillError{Err: relErr})
	}

	// Final messages written just before a natural exit are still in the pipe: the reader
	// finishes queueing them (and closes the queue itself) before Done reports the end.
	t := time.NewTimer(drainTimeout)
	select {
	case <-p.readerDone:
	case <-t.C:
		p.kill()
		outR.Close()
		<-p.readerDone
	}
	t.Stop()
	p.closeStop()
	// The process has exited, so a write still in flight fails and the close finishes.
	if !p.stdinEnd.settle(reapTimeout) {
		p.recordKillErr(errors.New("agent process input did not close after it exited"))
	}
	outR.Close()
	p.runCleanup(drained)
	p.mu.Lock()
	p.exitErr = exitErr
	if werr != nil {
		p.exitErr = errors.Join(exitErr, werr)
	}
	p.finished = true
	p.mu.Unlock()
	close(p.done)
}

// Close closes stdin for a graceful shutdown, then kills the process group after the standard
// bounded grace period. It is idempotent and returns once the process is reaped (bounded).
func (p *rpcProcess) Close() error {
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	p.stdinEnd.close()
	t := time.NewTimer(defaultShutdownTimeout)
	select {
	case <-p.done:
	case <-t.C:
		p.kill()
	}
	t.Stop()
	if err := p.waitReaped(); err != nil {
		p.mu.Lock()
		killErr := p.killErr
		p.mu.Unlock()
		if killErr != nil {
			return errors.Join(killErr, err)
		}
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var errs []error
	if p.killErr != nil {
		errs = append(errs, p.killErr)
	}
	if p.cleanupErr != nil {
		errs = append(errs, p.cleanupErr)
	}
	if !p.forced && p.exitErr != nil {
		errs = append(errs, fmt.Errorf("agent process exited with an error: %w", p.exitErr))
	}
	return errors.Join(errs...)
}

// send writes one bounded newline-delimited JSON message. Writes are serialized; cancellation
// after writing starts kills the process because a partial frame cannot be distinguished from a
// write that merely has not completed yet.
func (p *rpcProcess) send(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	if len(b)+1 > maxLineBytes {
		return errors.New("agent message is too large")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-p.stop:
		return p.closedErr()
	default:
	}
	select {
	case p.writeSem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-p.stop:
		return p.closedErr()
	}
	defer func() { <-p.writeSem }()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-p.stop:
		return p.closedErr()
	default:
	}

	werr := make(chan error, 1)
	go func() { werr <- p.writeLine(b) }()
	select {
	case err := <-werr:
		if err != nil {
			p.fail(err)
			return err
		}
		return nil
	case <-ctx.Done():
		err := ctx.Err()
		p.fail(fmt.Errorf("the message was cancelled while it was being sent: %w", err))
		<-werr // the kill closes stdin and unblocks the writer
		return err
	case <-p.stop:
		<-werr
		return p.closedErr()
	}
}

func (p *rpcProcess) writeLine(b []byte) error {
	if err := p.stdin.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		// Windows anonymous pipes have no deadlines: a write still blocked at writeTimeout
		// ends the process instead, which unblocks it as the deadline would.
		disarm := armWriteTimeout(writeTimeout, func() { p.fail(errRPCWriteTimeout) })
		defer disarm()
	}
	b = append(b[:len(b):len(b)], '\n')
	for len(b) > 0 {
		n, err := p.stdin.Write(b)
		if err != nil {
			return fmt.Errorf("write to agent process: %w", err)
		}
		if n == 0 {
			return fmt.Errorf("write to agent process: %w", io.ErrShortWrite)
		}
		b = b[n:]
	}
	return nil
}

// recv returns the next message in stdout order. Queued final messages remain available after
// the process exits; only an empty drained queue yields the closed error. Cancelling ctx only
// cancels this receive.
func (p *rpcProcess) recv(ctx context.Context) (rpcMessage, error) {
	if err := ctx.Err(); err != nil {
		return rpcMessage{}, err
	}
	select {
	case m, ok := <-p.inbound:
		if ok {
			return m, nil
		}
		return rpcMessage{}, p.closedErr()
	case <-ctx.Done():
		return rpcMessage{}, ctx.Err()
	}
}

// watchEOFExit bounds a process that closed stdout but stayed alive. A process that exits
// naturally within the grace period keeps its own exit status and queued output.
func (p *rpcProcess) watchEOFExit() {
	t := time.NewTimer(rpcEOFExitGrace)
	defer t.Stop()
	select {
	case <-p.done:
		return
	case <-t.C:
	}
	p.mu.Lock()
	finished := p.finished
	p.mu.Unlock()
	if !finished {
		p.fail(errRPCStdoutClosed)
	}
}

func (p *rpcProcess) readLoop(outR io.Reader) {
	defer close(p.readerDone)
	defer close(p.inbound)
	lr := newLineReader(outR, maxLineBytes)
	var cause error
	for {
		line, err := lr.next()
		if err != nil {
			if err != io.EOF {
				if errors.Is(err, errLineTooLong) {
					cause = errRPCOversize
				} else {
					cause = err
				}
			}
			break
		}
		m, err := decodeRPCMessage(line)
		if err != nil {
			cause = err
			break
		}
		select {
		case p.inbound <- m:
		case <-p.stop:
			return
		}
	}
	p.mu.Lock()
	closing := p.closing
	p.mu.Unlock()
	if cause != nil && !closing {
		p.fail(cause)
		return
	}
	// EOF means no more frames can ever arrive. Close stdin as well so a process that merely
	// closed stdout early is asked to terminate instead of lingering, and bound how long it
	// may stay alive without exiting.
	p.closeStop()
	p.stdinEnd.close()
	go p.watchEOFExit()
}

func decodeRPCMessage(line []byte) (rpcMessage, error) {
	var m rpcMessage
	if len(line) == 0 || line[0] != '{' {
		return m, fmt.Errorf("%w: not a JSON object", errRPCInvalid)
	}
	if err := json.Unmarshal(line, &m); err != nil {
		return m, fmt.Errorf("%w: malformed JSON", errRPCInvalid)
	}
	if m.JSONRPC != "" && m.JSONRPC != "2.0" {
		return m, fmt.Errorf("%w: unsupported version", errRPCInvalid)
	}
	if len(m.ID) > 0 && !validRPCID(m.ID) {
		return m, fmt.Errorf("%w: invalid id", errRPCInvalid)
	}
	hasResult := len(m.Result) > 0
	hasError := m.Error != nil
	if hasResult && hasError {
		return m, fmt.Errorf("%w: response has both result and error", errRPCInvalid)
	}
	if m.Method != "" {
		if hasResult || hasError {
			return m, fmt.Errorf("%w: request carries a response", errRPCInvalid)
		}
		return m, nil
	}
	if len(m.ID) == 0 {
		return m, fmt.Errorf("%w: neither method nor response id", errRPCInvalid)
	}
	if !hasResult && !hasError {
		return m, fmt.Errorf("%w: response has neither result nor error", errRPCInvalid)
	}
	return m, nil
}

// validRPCID accepts the numeric and string ids Codex and ACP use. Null, booleans, objects and
// arrays are not valid ids for this client's protocol and fail the process closed.
func validRPCID(id json.RawMessage) bool {
	id = bytes.TrimSpace(id)
	if len(id) == 0 {
		return false
	}
	if id[0] == '"' || id[0] == '-' {
		return true
	}
	return id[0] >= '0' && id[0] <= '9'
}
