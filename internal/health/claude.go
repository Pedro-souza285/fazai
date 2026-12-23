package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// ExitStatusError is a program that ran and exited non-zero.
type ExitStatusError struct{ Code int }

func (e *ExitStatusError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// ExecFunc runs a program and returns what it wrote to stdout; stderr is discarded because it may
// carry account details. A non-zero exit is an *ExitStatusError but stdout is still returned:
// `claude auth status` prints its answer and exits 1 when nobody is logged in. It must return only
// after the program and everything it started are reaped.
type ExecFunc func(ctx context.Context, exe string, args, env []string, dir string) (stdout []byte, err error)

// ClaudeOptions configures ClaudeProbe. The zero value checks the `claude` on PATH.
type ClaudeOptions struct {
	Executable string                                    // "" = claude from PATH
	LookPath   func(string) (string, error)              // default exec.LookPath; on Windows the .exe or npm shim in Env's PATH
	Env        []string                                  // KEY=VALUE base; default os.Environ(). Always passed through agent.SanitizedEnv
	Exec       ExecFunc                                  // default runs the program for real
	MkdirTemp  func(dir, pattern string) (string, error) // default os.MkdirTemp (the private tree on Windows); the working directory is always an empty private one
}

// maxCapture bounds what is read from the program; the answer is a few hundred bytes.
const maxCapture = 64 << 10

// subscriptionAuth lists the `authMethod` values known to be a Claude subscription login. Anything
// else, including a missing value, is not confirmed: the probe fails closed.
var subscriptionAuth = map[string]bool{"claude.ai": true}

// knownPlans are the plan names shown in the summary; any other value is left out, never echoed.
var knownPlans = map[string]bool{"free": true, "pro": true, "max": true, "team": true, "enterprise": true}

// ClaudeProbe checks that the Claude Code CLI exists and has a subscription login, using
// `claude auth status`, which reads local state and makes no model call. Only the login state, the
// auth method and the plan are read from its answer; the email, organization and paths in it are
// dropped and never reach a Result.
func ClaudeProbe(o ClaudeOptions) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		return []Result{checkClaude(ctx, o)}
	}}
}

func claudeResult(status Status, summary, fix, detail string) Result {
	return Result{Check: Claude, Required: true, Status: status, Summary: summary, Fix: fix, Detail: detail}
}

func checkClaude(ctx context.Context, o ClaudeOptions) (res Result) {
	name := o.Executable
	if name == "" {
		name = "claude"
	}
	base := o.Env
	if base == nil {
		base = os.Environ()
	}
	env := agent.SanitizedEnv(base) // injected variables get the same allowlist as the real ones

	var prog agentProgram
	var err error
	if o.LookPath != nil {
		var path string
		if path, err = o.LookPath(name); err == nil {
			prog = agentProgram{exe: path}
		}
	} else {
		// exec.LookPath on Linux; on Windows the .exe or npm shim in the check's own PATH.
		prog, err = lookupAgent(name, env)
	}
	if err != nil {
		r := lookupFailure("Claude Code", "claude",
			"Install Claude Code and make sure claude is on your PATH, then log in with claude auth login.", err)
		r.Label = ""
		return r
	}

	run := o.Exec
	if run == nil {
		run = runProgram
	}
	run = prog.stdout(run)
	// Claude Code reads project files from its working directory; an empty private one keeps this
	// check from ever touching the user's.
	tree, err := claudePrivateTree(base, o.MkdirTemp)
	if err != nil {
		return claudeResult(Failed, "Couldn't prepare a folder to check Claude Code", "", errDetail(err))
	}
	defer func() {
		res = withCleanup(res, "Claude Code", removeStep(tree))
		res.Label = ""
	}()
	dir := tree.Root()

	stdout, runErr := run(ctx, prog.exe, []string{"auth", "status"}, env, dir)
	var killErr *tools.GroupKillError
	if errors.As(runErr, &killErr) {
		// The check may still be running: don't claim it was stopped.
		return claudeResult(Failed, "Couldn't stop the Claude Code check", "Run claude auth status in a terminal to see what it is waiting for.", errDetail(killErr))
	}
	if ctx.Err() != nil {
		return claudeResult(Failed, "Claude Code didn't answer in time",
			"Run claude auth status in a terminal to see what it is waiting for.", ctx.Err().Error())
	}
	var st struct {
		LoggedIn     *bool  `json:"loggedIn"`
		AuthMethod   string `json:"authMethod"`
		APIProvider  string `json:"apiProvider"`
		Subscription string `json:"subscriptionType"`
	}
	if errors.Is(runErr, ErrOutputIncomplete) {
		// A cut-off answer could have said anything: fail closed instead of trusting what parsed.
		return claudeResult(Failed, "Can't confirm that Claude Code is logged in with a subscription",
			"Run claude auth status in a terminal to see its answer.", "its answer was incomplete")
	}
	var exit *ExitStatusError
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &st); err != nil || st.LoggedIn == nil {
		// Neither its output nor its stderr is quoted: both can name the account.
		detail := "unreadable answer"
		if errors.As(runErr, &exit) {
			detail = exit.Error()
		} else if runErr != nil {
			detail = "could not run"
		}
		return claudeResult(Failed, "Claude Code gave an unexpected answer to auth status",
			"Update Claude Code, then run claude auth status in a terminal.", detail)
	}
	fix := "Run claude auth login and choose your Claude subscription."
	// Fail closed: a subscription is claimed only for a clean exit, a login, a known subscription
	// auth method and the first-party provider. Provider and plan values are never echoed.
	switch {
	case !*st.LoggedIn:
		return claudeResult(Failed, "Claude Code isn't logged in", fix, "")
	case runErr != nil:
		detail := "could not run"
		if errors.As(runErr, &exit) {
			detail = exit.Error()
		}
		return claudeResult(Failed, "Can't confirm that Claude Code is logged in with a subscription", fix, detail)
	case st.APIProvider != "" && st.APIProvider != "firstParty":
		return claudeResult(Failed, "Claude Code is set up for another provider, not a Claude subscription", fix, "")
	case strings.Contains(strings.ToLower(st.AuthMethod), "api"):
		return claudeResult(Failed, "Claude Code uses an API key, not a Claude subscription", fix, "")
	case !subscriptionAuth[st.AuthMethod] || st.APIProvider != "firstParty":
		return claudeResult(Failed, "Can't confirm that Claude Code is logged in with a subscription", fix, "")
	}
	summary := "Logged in with a Claude subscription"
	if plan := strings.ToLower(st.Subscription); knownPlans[plan] {
		summary += " (" + plan + ")"
	}
	return claudeResult(OK, summary, "", "")
}

// ErrOutputIncomplete means the program's output was cut short (past the cap, or a process outside
// its group kept the pipe open), so an answer parsed from it can't be trusted.
var ErrOutputIncomplete = errors.New("program output incomplete or truncated")

// runProgram runs exe through the shared process runner (tools.RunProcess): its own process
// group, killed on cancel and once the program exits, reaped before returning, with bounded
// output and exactly the given environment. Stderr is captured by the runner and dropped here: it
// can name the account. A non-zero exit is an *ExitStatusError, truncated output is
// ErrOutputIncomplete.
func runProgram(ctx context.Context, exe string, args, env []string, dir string) ([]byte, error) {
	res, err := tools.RunProcess(ctx, tools.Cmd{
		Argv: append([]string{exe}, args...), Dir: dir, Env: env,
		MaxOutput: maxCapture, Lifetime: tools.ReapGroup,
	})
	if err != nil {
		return res.Stdout, err
	}
	if res.OutputIncomplete || res.StdoutDropped > 0 {
		return res.Stdout, ErrOutputIncomplete
	}
	if res.ExitCode != 0 {
		return res.Stdout, &ExitStatusError{Code: res.ExitCode}
	}
	return res.Stdout, nil
}
