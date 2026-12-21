package health

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nathabonfim59/fazai/internal/tools"
)

// OpenCodeOptions configures OpenCodeProbe. The zero value checks the `opencode` on PATH.
type OpenCodeOptions struct {
	Executable string                                    // "" = opencode from PATH
	LookPath   func(string) (string, error)              // default exec.LookPath; on Windows the .exe or npm shim in Env's PATH
	Env        []string                                  // KEY=VALUE base; default os.Environ(). Always passed through agent.SanitizedEnv
	Exec       CaptureExecFunc                           // default runs the program for real
	MkdirTemp  func(dir, pattern string) (string, error) // test seam; default the verified private tree; working and state dirs are always private
	DBPath     string                                    // source login database to consult; "" derives it from Env
}

// openCodePolicies deny every plugin, skill, MCP server, web search provider and tool permission
// in the isolated global config used only by the read-only auth list query. integration.use and
// integration.connect are deliberately not denied as wildcards: since v2.2.3 integration.use
// matches connected accounts/providers, and in v2.5 integration.connect filters integration.list
// (the source of auth list's entries) even though credential.list has no connect gate; denying
// either would hide the stored login this check is reading. Full sessions and credential imports
// keep their own connection denies elsewhere.
const openCodePolicies = `{
  "$schema": "https://opencode.ai/config.json",
  "policies": [
    {"action": "tool.use", "resource": "*", "effect": "deny"},
    {"action": "plugin.use", "resource": "*", "effect": "deny"},
    {"action": "skill.use", "resource": "*", "effect": "deny"},
    {"action": "mcp.use", "resource": "*", "effect": "deny"},
    {"action": "websearch.use", "resource": "*", "effect": "deny"}
  ]
}
`

type openCodeAuthIntegration struct {
	ID          *string                    `json:"id"`
	Name        *string                    `json:"name"`
	Connections *[]*openCodeAuthConnection `json:"connections"`
}

// openCodeAuthConnection models the tagged V2 Connection.Info schema without retaining secret or
// user-visible metadata. Credential methods are key, oauth or external; env entries carry a name.
type openCodeAuthConnection struct {
	Type   *string `json:"type"`
	ID     *string `json:"id"`
	Label  *string `json:"label"`
	Method *string `json:"method"`
	Name   *string `json:"name"`
}

type openCodeAuthCounts struct {
	stored   int
	envOnly  int
	external int
}

// parseOpenCodeAuthList validates the redacted V2 `auth list --format json` integration array,
// counting usable stored credentials (key/oauth methods), recognizable external-only credentials
// and exact env connections. Unknown connection types, methods or malformed entries reject the
// whole answer; nothing from the JSON is copied into diagnostics.
func parseOpenCodeAuthList(data []byte) (openCodeAuthCounts, bool) {
	var list []*openCodeAuthIntegration
	if err := json.Unmarshal(data, &list); err != nil {
		return openCodeAuthCounts{}, false
	}
	var counts openCodeAuthCounts
	for _, integration := range list {
		if integration == nil || integration.ID == nil || *integration.ID == "" ||
			integration.Name == nil || *integration.Name == "" || integration.Connections == nil {
			return openCodeAuthCounts{}, false
		}
		for _, c := range *integration.Connections {
			if c == nil || c.Type == nil {
				return openCodeAuthCounts{}, false
			}
			switch *c.Type {
			case "credential":
				if c.ID == nil || *c.ID == "" || c.Label == nil || c.Method == nil {
					return openCodeAuthCounts{}, false
				}
				switch *c.Method {
				case "key", "oauth":
					counts.stored++
				case "external":
					counts.external++
				default:
					return openCodeAuthCounts{}, false
				}
			case "env":
				if c.Name == nil || *c.Name == "" {
					return openCodeAuthCounts{}, false
				}
				counts.envOnly++
			default:
				return openCodeAuthCounts{}, false
			}
		}
	}
	return counts, true
}

// OpenCodeProbe checks that the OpenCode CLI exists, reports its version, and has a locally
// stored login using `opencode --version` and `opencode auth list --format json --standalone`.
// The list command is run with a private working directory, a private home/state tree, and an
// isolated global config that denies plugins, skills, MCP servers, web search and tool
// permissions; it consults only the source login database. Environment-only credentials are not a
// login: inherited API-key variables are stripped from the sanitized environment and connection
// metadata is classified without echoing ids, labels or methods. Only the version token and
// whether a usable stored connection exists are read; account labels, ids, keys and output text
// are never echoed.
func OpenCodeProbe(o OpenCodeOptions) Probe {
	return Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		return []Result{checkOpenCode(ctx, o)}
	}}
}

func checkOpenCode(ctx context.Context, o OpenCodeOptions) (res Result) {
	const (
		label = "OpenCode"
		app   = "opencode"
	)
	name := o.Executable
	if name == "" {
		name = app
	}
	base := o.Env
	if base == nil {
		base = os.Environ()
	}
	env := sanitizedNonClaudeEnv(base)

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
		return lookupFailure(label, app, "Install OpenCode and make sure opencode is on your PATH, then log in with opencode auth login.", err)
	}
	path, err := resolveExecutable(prog.exe)
	if err != nil {
		return agentResult(label, Failed, "Couldn't resolve the OpenCode path", "Check that opencode is on your PATH.", errDetail(err))
	}

	tree, err := preparePrivateDir(base, o.MkdirTemp)
	if err != nil {
		return agentResult(label, Failed, "Couldn't prepare a folder to check OpenCode", "", errDetail(err))
	}
	defer func() { res = withCleanup(res, label, removeStep(tree)) }()

	dirs := map[string]string{}
	for key, dirName := range map[string]string{
		"cwd": "cwd", "home": "home", "configHome": "config-home", "config": "config",
		"dataHome": "data-home", "cacheHome": "cache-home", "stateHome": "state-home",
		"runtime": "runtime", "tmp": "tmp",
	} {
		p, err := tree.Mkdir(dirName)
		if err != nil {
			return agentResult(label, Failed, "Couldn't prepare a folder to check OpenCode", "", errDetail(err))
		}
		dirs[key] = p
	}
	configFile := filepath.Join(dirs["config"], "opencode.json")
	if err := os.WriteFile(configFile, []byte(openCodePolicies), 0o600); err != nil {
		return agentResult(label, Failed, "Couldn't prepare a folder to check OpenCode", "", errDetail(err))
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
				"Set OPENCODE_DB or XDG_DATA_HOME to an absolute path, then check again.", errDetail(err))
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
				"Check permissions on your OpenCode data folder, then run opencode auth list in a terminal.", errDetail(statErr))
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
	env = openCodePlatformEnv(env, dirs)

	run := o.Exec
	if run == nil {
		run = runCapture
	}
	run = prog.capture(run)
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
			"Run opencode auth list in a terminal to see what it is waiting for.", errDetail(killErr))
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
	counts, ok := parseOpenCodeAuthList(trimmed)
	if !ok {
		return agentResult(label, Failed, "OpenCode gave an unexpected answer to auth list",
			"Update OpenCode, then run opencode auth list in a terminal.", detail)
	}
	switch {
	case counts.stored > 0:
		if !sourceLinked {
			return agentResult(label, Failed, "Can't confirm that OpenCode is logged in",
				"Run opencode auth list in a terminal to see its answer.", "login list didn't match the source account database")
		}
		return agentResult(label, OK, "Logged in to OpenCode ("+version+")", "", "")
	case counts.external > 0:
		return agentResult(label, Failed, "OpenCode only has an unsupported credential, not a saved login",
			"Run opencode auth login and choose an API key or OAuth account.", "stored credential isn't usable for this check")
	case counts.envOnly > 0:
		return agentResult(label, Failed, "OpenCode only has credentials from the environment, not a saved login", fixLogin, "")
	default:
		return agentResult(label, Failed, "OpenCode isn't logged in", fixLogin, "")
	}
}

// openCodeSourceDB derives the source OpenCode V2 login database path from the unsanitized base
// environment: OPENCODE_DB (absolute or relative to the data directory), then XDG_DATA_HOME, then
// HOME/.local/share. This is the same resolution the CLI uses for its usual opencode.db.
func openCodeSourceDB(base []string) string {
	dataDir := envValue(base, "XDG_DATA_HOME")
	home := envValue(base, userHomeVar)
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
