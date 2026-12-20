package health

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/tools"
)

// CodexOptions configures CodexProbe. The zero value checks the `codex` on PATH.
type CodexOptions struct {
	Executable string                                    // "" = codex from PATH
	LookPath   func(string) (string, error)              // test seam; production uses agent.ResolveCodexExecutable
	Env        []string                                  // KEY=VALUE base; default os.Environ(). Always passed through agent.CodexIsolatedEnv
	Exec       CaptureExecFunc                           // default runs the program for real
	MkdirTemp  func(dir, pattern string) (string, error) // default os.MkdirTemp; working and home dirs are always private
}

// CodexProbe checks that the Codex CLI exists, reports its version, and is logged in with a
// ChatGPT account using `codex --version` and `codex login status`. Both read local state and make
// no model call. Production executable resolution, version parsing and the sanitized private
// environment are the exact helpers used by Codex runtime sessions. The commands run in a private
// empty working directory with isolated HOME, CODEX_HOME, XDG and TMPDIR paths, and the status
// command forces the file auth store so no user config is loaded. Its only auth source is a
// symlink to the user's existing regular auth.json (never a copy of credentials); provider config,
// .env files, plugins, MCP servers, hooks and keyring auth in the user's Codex home are not
// consulted. API-key variables, provider overrides and Claude tokens are stripped by the shared
// Codex environment. Only the exact ChatGPT status line and version token are read; account
// identifiers, keys and other output never reach a Result.
func CodexProbe(o CodexOptions) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		return []Result{checkCodex(ctx, o)}
	}}
}

func checkCodex(ctx context.Context, o CodexOptions) Result {
	const (
		label = "Codex CLI"
		app   = "codex"
	)
	name := o.Executable
	if name == "" {
		name = app
	}
	lookupFailed := func(err error) Result {
		if permissionDenied(err) {
			return agentResult(label, Failed, "Codex CLI can't be run", "Check that the codex program is executable by your user.", err.Error())
		}
		return agentResult(label, Failed, "Codex CLI isn't installed",
			"Install Codex CLI and make sure codex is on your PATH, then log in with codex login.", err.Error())
	}
	var path string
	var err error
	if o.LookPath != nil {
		// Tests keep the narrow LookPath seam; production below uses the exact runtime resolver so
		// PATH shims (mise and similar) resolve identically before the private cwd is entered.
		path, err = o.LookPath(name)
		if err != nil {
			return lookupFailed(err)
		}
		path, err = resolveExecutable(path)
		if err != nil {
			return agentResult(label, Failed, "Couldn't resolve the Codex CLI path", "Check that codex is on your PATH.", err.Error())
		}
	} else {
		path, err = agent.ResolveCodexExecutable(name)
		if err != nil {
			return lookupFailed(err)
		}
	}

	base := o.Env
	if base == nil {
		base = os.Environ()
	}
	root, err := preparePrivateDir(base, o.MkdirTemp)
	if err != nil {
		return agentResult(label, Failed, "Couldn't prepare a folder to check Codex CLI", "", err.Error())
	}
	defer removePrivateDir(root)

	cwd := filepath.Join(root, "cwd")
	codexHome := filepath.Join(root, "codex")
	for _, name := range []string{"cwd", "home", "config", "data", "state", "cache", "runtime", "tmp", "codex"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			return agentResult(label, Failed, "Couldn't prepare a folder to check Codex CLI", "", err.Error())
		}
	}

	sourceHome := envValue(base, "CODEX_HOME")
	if sourceHome == "" {
		sourceUserHome := envValue(base, "HOME")
		if sourceUserHome == "" {
			sourceUserHome, _ = os.UserHomeDir()
		}
		if sourceUserHome != "" {
			sourceHome = filepath.Join(sourceUserHome, ".codex")
		}
	}
	hasFileAuth := false
	if sourceHome != "" {
		sourceHome, err = filepath.Abs(sourceHome)
		if err != nil {
			return agentResult(label, Failed, "Couldn't resolve the Codex login folder", "Set HOME or CODEX_HOME to an absolute path, then check again.", err.Error())
		}
		sourceAuth := filepath.Join(sourceHome, "auth.json")
		info, statErr := os.Stat(sourceAuth)
		switch {
		case statErr == nil:
			if !info.Mode().IsRegular() {
				return agentResult(label, Failed, "Codex login file isn't a regular file",
					"Run codex login and sign in with ChatGPT.", "auth.json is not a regular file")
			}
			hasFileAuth = true
			// Link the existing login file, never copy its contents. Runtime sessions consult the
			// same auth source without loading the user's Codex configuration.
			if err := os.Symlink(sourceAuth, filepath.Join(codexHome, "auth.json")); err != nil {
				return agentResult(label, Failed, "Couldn't prepare a folder to check Codex CLI", "", err.Error())
			}
		case errors.Is(statErr, fs.ErrNotExist):
			// No file login; the status check below reports it, including keyring-only logins.
		default:
			return agentResult(label, Failed, "Couldn't read Codex login state",
				"Check permissions on your Codex auth file, then run codex login status in a terminal.", statErr.Error())
		}
	}

	env := agent.CodexIsolatedEnv(base, root)
	run := o.Exec
	if run == nil {
		run = runCapture
	}

	version, failed := readVersionParsed(ctx, label, app, path, run, env, cwd, agent.ParseCodexVersion)
	if failed != nil {
		return *failed
	}
	// Runtime sessions use the strict app-server config contract validated against the shared
	// minimum; fail clearly on older or prerelease CLIs instead of running options their schema
	// might not support.
	if !agent.CodexVersionSupported(version) {
		fix := "Update Codex CLI to version " + agent.CodexMinimumVersion + " or newer, then run codex login status in a terminal."
		if _, stable := parseStableVersion(version); stable {
			return agentResult(label, Failed, "Codex CLI is too old", fix, "found "+version)
		}
		return agentResult(label, Failed, "Codex CLI version isn't supported", fix, "found "+version)
	}

	stdout, stderr, runErr := run(ctx, path, []string{"login", "status", "-c", `cli_auth_credentials_store="file"`}, env, cwd)
	var killErr *tools.GroupKillError
	if errors.As(runErr, &killErr) {
		return agentResult(label, Failed, "Couldn't stop the Codex CLI check",
			"Run codex login status in a terminal to see what it is waiting for.", killErr.Error())
	}
	if ctx.Err() != nil {
		return agentResult(label, Failed, "Codex CLI didn't answer in time",
			"Run codex login status in a terminal to see what it is waiting for.", ctx.Err().Error())
	}
	if errors.Is(runErr, ErrOutputIncomplete) {
		return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT",
			"Run codex login status in a terminal to see its answer.", "its answer was incomplete")
	}

	// `codex login status` writes its answer to stderr (stdout is empty), but a warning line may
	// precede it and a future version may move the answer. Scan both streams for known status
	// lines without ever echoing any line; unknown lines (warnings) are ignored and conflicting
	// known statuses fail closed.
	const (
		codexChatGPT = iota + 1
		codexNotLoggedIn
		codexAPIKey
		codexOtherLogin
		codexStatusError
	)
	status := 0
	conflict := false
	keyringError := false
	scan := func(stream []byte) {
		for _, raw := range strings.Split(string(stream), "\n") {
			line := strings.TrimSpace(raw)
			class := 0
			switch {
			case line == "Not logged in":
				class = codexNotLoggedIn
			case line == "Logged in using ChatGPT":
				class = codexChatGPT
			case strings.HasPrefix(line, "API key configured"):
				class = codexAPIKey
			case strings.HasPrefix(line, "Logged in using "):
				class = codexOtherLogin
			case strings.HasPrefix(line, "Error checking login status"):
				class = codexStatusError
				if strings.Contains(strings.ToLower(line), "keyring") {
					keyringError = true
				}
			}
			if class == 0 {
				continue
			}
			if status != 0 && status != class {
				conflict = true
			}
			status = class
		}
	}
	scan(stderr)
	scan(stdout)

	detail := "unreadable answer"
	var exit *ExitStatusError
	if errors.As(runErr, &exit) {
		detail = exit.Error()
	} else if runErr != nil {
		// keep the generic detail; the runner error may carry paths or account data
		detail = "could not run"
	}

	fix := "Run codex login and sign in with ChatGPT."
	if conflict {
		return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix, "conflicting login statuses")
	}
	switch status {
	case codexNotLoggedIn:
		if !hasFileAuth {
			fix = "Run codex login and sign in with ChatGPT. Keyring-only logins aren't supported by this check."
		}
		return agentResult(label, Failed, "Codex isn't logged in", fix, "")
	case codexAPIKey:
		return agentResult(label, Failed, "Codex uses an API key, not a ChatGPT login", fix, "")
	case codexStatusError:
		if keyringError {
			return agentResult(label, Failed, "Codex keyring-only logins aren't supported by this check",
				"Log in with file storage by running codex login, then check again.", "keyring login could not be read")
		}
		return agentResult(label, Failed, "Couldn't read Codex login state",
			"Check permissions on your Codex auth file, then run codex login status in a terminal.", "could not read login state")
	case codexChatGPT:
		if runErr != nil {
			return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix, detail)
		}
		if !hasFileAuth {
			return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix,
				"login status didn't match the linked auth file")
		}
		return agentResult(label, OK, "Logged in using ChatGPT (codex "+version+")", "", "")
	case codexOtherLogin:
		return agentResult(label, Failed, "Can't confirm that Codex is logged in with ChatGPT", fix, "")
	default:
		return agentResult(label, Failed, "Codex gave an unexpected answer to login status",
			"Update Codex CLI, then run codex login status in a terminal.", detail)
	}
}
