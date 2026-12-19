package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// OpenCodeOptions configures OpenCodeProbe. The zero value checks the `opencode` on PATH.
type OpenCodeOptions struct {
	Executable string                                    // "" = opencode from PATH
	LookPath   func(string) (string, error)              // default exec.LookPath
	Env        []string                                  // KEY=VALUE base; default os.Environ(). Always passed through agent.SanitizedEnv
	Exec       CaptureExecFunc                           // default runs the program for real
	MkdirTemp  func(dir, pattern string) (string, error) // default os.MkdirTemp; working and state dirs are always private
	DBPath     string                                    // source login database to consult; "" derives it from Env
}

// openCodePolicies deny every plugin, skill, MCP server, web search provider and integration
// connection in the isolated global config. integration.use is deliberately not denied with a
// wildcard: in OpenCode V2 it matches connected accounts/providers, so denying it would hide the
// stored login this check is reading.
const openCodePolicies = `{
  "$schema": "https://opencode.ai/config.json",
  "policies": [
    {"action": "tool.use", "resource": "*", "effect": "deny"},
    {"action": "plugin.use", "resource": "*", "effect": "deny"},
    {"action": "skill.use", "resource": "*", "effect": "deny"},
    {"action": "mcp.use", "resource": "*", "effect": "deny"},
    {"action": "websearch.use", "resource": "*", "effect": "deny"},
    {"action": "integration.connect", "resource": "*", "effect": "deny"}
  ]
}
`

// OpenCodeProbe checks that the OpenCode CLI exists, reports its version, and has a locally
// stored login using `opencode --version` and `opencode auth list --format json --standalone`.
// The list command is run with a private working directory, a private home/state tree, and an
// isolated global config that denies plugins, skills, MCP servers, web search and new integration
// connections; it consults only the source login database. Environment-only credentials are not a
// login: inherited API-key variables are stripped from the sanitized environment and connection
// metadata is filtered to count stored accounts. Only the version token and whether a stored
// connection exists are read; account labels, ids, keys and output text are never echoed.
func OpenCodeProbe(o OpenCodeOptions) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		return []Result{checkOpenCode(ctx, o)}
	}}
}

func checkOpenCode(ctx context.Context, o OpenCodeOptions) Result {
	const (
		label = "OpenCode"
		app   = "opencode"
	)
	name := o.Executable
	if name == "" {
		name = app
	}
	look := o.LookPath
	if look == nil {
		look = exec.LookPath
	}
	path, err := look(name)
	if err != nil {
		if permissionDenied(err) {
			return agentResult(label, Failed, "OpenCode can't be run", "Check that the opencode program is executable by your user.", err.Error())
		}
		return agentResult(label, Failed, "OpenCode isn't installed",
			"Install OpenCode and make sure opencode is on your PATH, then log in with opencode auth login.", err.Error())
	}
	path, err = resolveExecutable(path)
	if err != nil {
		return agentResult(label, Failed, "Couldn't resolve the OpenCode path", "Check that opencode is on your PATH.", err.Error())
	}

	base := o.Env
	if base == nil {
		base = os.Environ()
	}
	env := sanitizedNonClaudeEnv(base)

	root, err := preparePrivateDir(base, o.MkdirTemp)
	if err != nil {
		return agentResult(label, Failed, "Couldn't prepare a folder to check OpenCode", "", err.Error())
	}
	defer removePrivateDir(root)

	dirs := map[string]string{
		"cwd":        filepath.Join(root, "cwd"),
		"home":       filepath.Join(root, "home"),
		"configHome": filepath.Join(root, "config-home"),
		"config":     filepath.Join(root, "config"),
		"dataHome":   filepath.Join(root, "data-home"),
		"cacheHome":  filepath.Join(root, "cache-home"),
		"stateHome":  filepath.Join(root, "state-home"),
		"runtime":    filepath.Join(root, "runtime"),
		"tmp":        filepath.Join(root, "tmp"),
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return agentResult(label, Failed, "Couldn't prepare a folder to check OpenCode", "", err.Error())
		}
	}
	configFile := filepath.Join(dirs["config"], "opencode.json")
	if err := os.WriteFile(configFile, []byte(openCodePolicies), 0o600); err != nil {
		return agentResult(label, Failed, "Couldn't prepare a folder to check OpenCode", "", err.Error())
	}

	// Keep login state in its source database while moving every log/cache/config/state path into
	// the private tree. If the source database doesn't exist there is no stored V2 login to read;
	// use the private path so the CLI cannot create a database in the user's data directory.
	// Permission and special-file errors are reported instead of silently reading as logged out.
	sourceDB := o.DBPath
	if sourceDB == "" {
		sourceDB = openCodeSourceDB(base)
	}
	sourceLinked := false
	dbPath := filepath.Join(dirs["dataHome"], "opencode", "opencode.db")
	if sourceDB != "" && sourceDB != ":memory:" {
		sourceDB, err = filepath.Abs(sourceDB)
		if err != nil {
			return agentResult(label, Failed, "Couldn't resolve the OpenCode login database",
				"Set OPENCODE_DB or XDG_DATA_HOME to an absolute path, then check again.", err.Error())
		}
		info, statErr := os.Stat(sourceDB)
		switch {
		case statErr == nil:
			if !info.Mode().IsRegular() {
				return agentResult(label, Failed, "OpenCode login database isn't a regular file",
					"Run opencode auth login to connect a provider.", "database path is not a regular file")
			}
			sourceLinked = true
			dbPath = sourceDB
		case errors.Is(statErr, fs.ErrNotExist):
			// No source V2 database; keep the private path so no file is created in the user's tree.
		default:
			return agentResult(label, Failed, "Couldn't read OpenCode login state",
				"Check permissions on your OpenCode data folder, then run opencode auth list in a terminal.", statErr.Error())
		}
	}

	env = setEnv(env, "HOME", dirs["home"])
	env = setEnv(env, "XDG_CONFIG_HOME", dirs["configHome"])
	env = setEnv(env, "XDG_DATA_HOME", dirs["dataHome"])
	env = setEnv(env, "XDG_CACHE_HOME", dirs["cacheHome"])
	env = setEnv(env, "XDG_STATE_HOME", dirs["stateHome"])
	env = setEnv(env, "XDG_RUNTIME_DIR", dirs["runtime"])
	env = setEnv(env, "TMPDIR", dirs["tmp"])
	env = setEnv(env, "OPENCODE_CONFIG_DIR", dirs["config"])
	env = setEnv(env, "OPENCODE_CONFIG", configFile)
	env = setEnv(env, "OPENCODE_DB", dbPath)
	env = setEnv(env, "OPENCODE_DISABLE_PROJECT_CONFIG", "1")
	env = setEnv(env, "OPENCODE_CONFIG_PROJECT_DISABLE", "1")
	env = setEnv(env, "OPENCODE_DISABLE_CLAUDE_CODE", "1")
	env = setEnv(env, "OPENCODE_DISABLE_AUTOUPDATE", "1")
	env = setEnv(env, "OPENCODE_DISABLE_MODELS_FETCH", "1")

	run := o.Exec
	if run == nil {
		run = runCapture
	}
	dir := dirs["cwd"]

	version, failed := readVersion(ctx, label, app, path, run, env, dir)
	if failed != nil {
		return *failed
	}
	if !versionAtLeast(version, [3]int{2, 2, 6}) {
		if _, stable := parseStableVersion(version); stable {
			return agentResult(label, Failed, "OpenCode is too old",
				"Update OpenCode to version 2.2.6 or newer, then run opencode auth list in a terminal.", "found "+version)
		}
		return agentResult(label, Failed, "OpenCode version isn't supported",
			"Update OpenCode to a stable version 2.2.6 or newer, then run opencode auth list in a terminal.", "found "+version)
	}

	stdout, _, runErr := run(ctx, path, []string{"auth", "list", "--format", "json", "--standalone", "--log-level", "none"}, env, dir)
	var killErr *tools.GroupKillError
	if errors.As(runErr, &killErr) {
		return agentResult(label, Failed, "Couldn't stop the OpenCode check",
			"Run opencode auth list in a terminal to see what it is waiting for.", killErr.Error())
	}
	if ctx.Err() != nil {
		return agentResult(label, Failed, "OpenCode didn't answer in time",
			"Run opencode auth list in a terminal to see what it is waiting for.", ctx.Err().Error())
	}
	if errors.Is(runErr, ErrOutputIncomplete) {
		return agentResult(label, Failed, "Can't confirm that OpenCode is logged in",
			"Run opencode auth list in a terminal to see its answer.", "its answer was incomplete")
	}

	fixLogin := "Run opencode auth login to connect a provider."
	var exit *ExitStatusError
	detail := "unreadable answer"
	if errors.As(runErr, &exit) {
		detail = exit.Error()
	} else if runErr != nil {
		detail = "could not run"
	}
	trimmed := bytes.TrimSpace(stdout)
	if runErr != nil || len(trimmed) == 0 || trimmed[0] != '[' {
		return agentResult(label, Failed, "OpenCode gave an unexpected answer to auth list",
			"Update OpenCode, then run opencode auth list in a terminal.", detail)
	}
	var list []struct {
		Connections []struct {
			Type string `json:"type"`
		} `json:"connections"`
	}
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return agentResult(label, Failed, "OpenCode gave an unexpected answer to auth list",
			"Update OpenCode, then run opencode auth list in a terminal.", detail)
	}
	var stored, envOnly, unknown int
	for _, integration := range list {
		for _, c := range integration.Connections {
			switch c.Type {
			case "credential":
				stored++
			case "environment":
				envOnly++
			default:
				unknown++
			}
		}
	}
	switch {
	case stored > 0:
		if !sourceLinked {
			return agentResult(label, Failed, "Can't confirm that OpenCode is logged in",
				"Run opencode auth list in a terminal to see its answer.", "login list didn't match the source account database")
		}
		return agentResult(label, OK, "Logged in to OpenCode ("+version+")", "", "")
	case envOnly > 0:
		return agentResult(label, Failed, "OpenCode only has credentials from the environment, not a saved login", fixLogin, "")
	case unknown > 0:
		return agentResult(label, Failed, "OpenCode gave an unexpected answer to auth list",
			"Update OpenCode, then run opencode auth list in a terminal.", detail)
	default:
		return agentResult(label, Failed, "OpenCode isn't logged in", fixLogin, "")
	}
}

// openCodeSourceDB derives the source OpenCode V2 login database path from the unsanitized base
// environment: OPENCODE_DB (absolute or relative to the data directory), then XDG_DATA_HOME, then
// HOME/.local/share. This is the same resolution the CLI uses for its usual opencode.db.
func openCodeSourceDB(base []string) string {
	dataDir := envValue(base, "XDG_DATA_HOME")
	home := envValue(base, "HOME")
	if dataDir == "" {
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		if home == "" {
			return ""
		}
		dataDir = filepath.Join(home, ".local", "share")
	}
	dataDir = filepath.Join(dataDir, "opencode")
	var p string
	if db := envValue(base, "OPENCODE_DB"); db != "" {
		if db == ":memory:" || filepath.IsAbs(db) {
			return db
		}
		p = filepath.Join(dataDir, db)
	} else {
		p = filepath.Join(dataDir, "opencode.db")
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
