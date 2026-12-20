package agent

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	codexMemoryPrefix  = "fazai-codex-"
	codexMCPTimeoutSec = 600.0
)

// codexLaunchSpec is the isolated process launch prepared for the Codex app-server. The RPC
// transport (added later) owns starting and reaping the process; cleanup removes the private
// tree, including the auth symlink and generated config, without touching the user's files.
type codexLaunchSpec struct {
	exe     string
	args    []string
	env     []string
	cwd     string
	cleanup func() error
	secrets []string
}

// prepareCodexLaunch prepares Codex's isolated configuration and memory-backed directory tree.
// It never starts the process and never reads auth.json: only its path is symlinked into the
// fresh CODEX_HOME so the ChatGPT login stays in the user's own file.
//
// The config fields are restricted to the installed 0.177.4 schema
// (codex-rs/core/config.schema.json): no unknown keys may be introduced when --strict-config is
// passed to app-server.
func prepareCodexLaunch(opts Options) (*codexLaunchSpec, error) {
	kind := NormalizeKind(opts.Kind)
	if kind != core.AgentCodex {
		return nil, fmt.Errorf("agent: %s isn't supported by the Codex backend", kind)
	}
	if err := opts.validate(); err != nil {
		return nil, err
	}

	// Resolve executables before any private working directory exists, so a relative
	// executable or PATH lookup can never change meaning once the child has a new cwd.
	codexExe, err := resolveExecutable(opts.Executable, "codex")
	if err != nil {
		return nil, err
	}
	mcpExe := opts.MCPExecutable
	if mcpExe == "" {
		self, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("find the fazai executable: %w", err)
		}
		mcpExe = self
	}
	mcpExe, err = resolveExecutable(mcpExe, "")
	if err != nil {
		return nil, err
	}

	baseEnv := opts.Env
	if baseEnv == nil {
		baseEnv = os.Environ()
	}
	authSrc, err := codexAuthSource(baseEnv)
	if err != nil {
		return nil, err
	}

	priv, err := newPrivateDir(baseEnv, codexMemoryPrefix)
	if err != nil {
		return nil, err
	}
	cleanup := func() error { return priv.remove() }
	success := false
	defer func() {
		if !success {
			_ = cleanup()
		}
	}()

	cwd, err := priv.mkdir("cwd")
	if err != nil {
		return nil, err
	}
	home, err := priv.mkdir("home")
	if err != nil {
		return nil, err
	}
	config, err := priv.mkdir("config")
	if err != nil {
		return nil, err
	}
	data, err := priv.mkdir("data")
	if err != nil {
		return nil, err
	}
	state, err := priv.mkdir("state")
	if err != nil {
		return nil, err
	}
	cache, err := priv.mkdir("cache")
	if err != nil {
		return nil, err
	}
	runtimeDir, err := priv.mkdir("runtime")
	if err != nil {
		return nil, err
	}
	tmp, err := priv.mkdir("tmp")
	if err != nil {
		return nil, err
	}
	codexHome, err := priv.mkdir("codex")
	if err != nil {
		return nil, err
	}

	// The working directory must start empty: no project instructions, skills or files from the
	// user's tree can be discovered from it.
	entries, err := os.ReadDir(cwd)
	if err != nil {
		return nil, fmt.Errorf("verify Codex working directory: %w", err)
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("agent: Codex working directory is not empty")
	}

	configPath := filepath.Join(codexHome, "config.toml")
	if err := writeCodexConfig(configPath, mcpExe, opts.Socket, opts.SessionCapability); err != nil {
		return nil, err
	}
	authDst := filepath.Join(codexHome, "auth.json")
	if err := os.Symlink(authSrc, authDst); err != nil {
		return nil, fmt.Errorf("link Codex login into private home: %w", err)
	}
	if got, err := os.Readlink(authDst); err != nil {
		return nil, fmt.Errorf("verify Codex login link: %w", err)
	} else if got != authSrc {
		return nil, fmt.Errorf("agent: Codex login link points to %q, want %q", got, authSrc)
	}

	childEnv := codexChildEnv(baseEnv, codexDirs{
		home:      home,
		config:    config,
		data:      data,
		state:     state,
		cache:     cache,
		runtime:   runtimeDir,
		tmp:       tmp,
		codexHome: codexHome,
	})
	secrets := append([]string{opts.SessionCapability}, secretValues(childEnv)...)

	success = true
	return &codexLaunchSpec{
		exe:     codexExe,
		args:    []string{"app-server", "--strict-config", "--stdio"},
		env:     childEnv,
		cwd:     cwd,
		cleanup: cleanup,
		secrets: secrets,
	}, nil
}

// codexAuthSource locates the user's existing Codex login. It only stats auth.json: the file is
// never opened or copied, so no credentials leave the user's CODEX_HOME.
func codexAuthSource(baseEnv []string) (string, error) {
	codexHome := envValue(baseEnv, "CODEX_HOME")
	if codexHome == "" {
		home := envValue(baseEnv, "HOME")
		if home == "" {
			return "", fmt.Errorf("agent: cannot find Codex login: neither CODEX_HOME nor HOME is set")
		}
		codexHome = filepath.Join(home, ".codex")
	}
	absHome, err := filepath.Abs(codexHome)
	if err != nil {
		return "", fmt.Errorf("resolve Codex home: %w", err)
	}
	auth := filepath.Join(absHome, "auth.json")
	st, err := os.Stat(auth)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("agent: Codex isn't logged in: no auth.json in %s", absHome)
		}
		return "", fmt.Errorf("agent: cannot access Codex login %s: %w", auth, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("agent: Codex login %s is not a regular file", auth)
	}
	return auth, nil
}

type codexDirs struct {
	home      string
	config    string
	data      string
	state     string
	cache     string
	runtime   string
	tmp       string
	codexHome string
}

// codexEnvDropped removes Claude-only variables, provider/API/credential overrides and fazai's
// own socket/capability from the child environment regardless of future allowlist edits.
func codexEnvDropped(key string) bool {
	if envDenied(key) {
		return true
	}
	upper := strings.ToUpper(key)
	switch upper {
	case "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER":
		return true
	}
	for _, prefix := range []string{"CLAUDE_", "ANTHROPIC_", "OPENAI_", "CODEX_", "FAZAI_"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// codexChildEnv derives the minimal Codex environment from the sanitized base environment and
// points every writable root (HOME, XDG, CODEX_HOME, TMPDIR) at the private memory tree.
func codexChildEnv(baseEnv []string, dirs codexDirs) []string {
	kept := map[string]string{}
	for _, kv := range sanitizedEnv(baseEnv) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || codexEnvDropped(k) {
			continue
		}
		kept[k] = v
	}
	kept["HOME"] = dirs.home
	kept["XDG_CONFIG_HOME"] = dirs.config
	kept["XDG_DATA_HOME"] = dirs.data
	kept["XDG_STATE_HOME"] = dirs.state
	kept["XDG_CACHE_HOME"] = dirs.cache
	kept["XDG_RUNTIME_DIR"] = dirs.runtime
	kept["CODEX_HOME"] = dirs.codexHome
	kept["TMPDIR"] = dirs.tmp

	keys := make([]string, 0, len(kept))
	for k := range kept {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+kept[k])
	}
	return out
}

// tomlQuote encodes a TOML basic string. Quotes, backslashes and control characters are escaped
// so paths, sockets and capabilities cannot inject config keys or break out of the table.
func tomlQuote(s string) (string, error) {
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("value is not valid UTF-8")
	}
	if strings.ContainsRune(s, 0) {
		return "", fmt.Errorf("value contains NUL")
	}
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String(), nil
}

// codexConfigTOML builds the strict config.toml. Every key is defined by the installed 0.177.4
// schema; the fazai MCP entry is the only server and is limited to direct model exposure.
func codexConfigTOML(mcpExe, socket, capability string) (string, error) {
	qExe, err := tomlQuote(mcpExe)
	if err != nil {
		return "", fmt.Errorf("quote MCP executable: %w", err)
	}
	qSocket, err := tomlQuote(socket)
	if err != nil {
		return "", fmt.Errorf("quote socket path: %w", err)
	}
	qCapability, err := tomlQuote(capability)
	if err != nil {
		return "", fmt.Errorf("quote session capability: %w", err)
	}

	var b strings.Builder
	b.WriteString(`model_provider = "openai"
forced_login_method = "chatgpt"
cli_auth_credentials_store = "file"
sandbox_mode = "read-only"
approval_policy = "never"
web_search = "disabled"
allow_login_shell = false
check_for_update_on_startup = false
include_apps_instructions = false
include_collaboration_mode_instructions = false
include_environment_context = false
include_permissions_instructions = false
project_doc_max_bytes = 0
notify = []

[features]
agent_message_board = false
agent_message_board_mcp = false
analytics_plan_history = false
apps = false
apps_early_resource_discovery = false
browser_annotation_api = false
browser_use = false
browser_use_external = false
browser_use_full_cdp_access = false
catalog_apps_instructions = false
code_mode = false
code_mode_all_tools_schema = false
code_mode_buffered_exec = false
code_mode_host = false
code_mode_host_grpc = false
code_mode_host_output_truncation = false
code_mode_interrupt = false
code_mode_mcp_result_dedup = false
code_mode_only = false
code_mode_only_strict_3p_tools = false
code_mode_prewarm = false
code_mode_schema_composition = false
code_mode_tool_description_first = false
code_mode_tool_search = false
codex_hooks = false
collab = false
collaboration_modes = false
computer_use = false
connectors = false
daemon_auto_start = false
defer_image_generation = false
enable_fanout = false
enable_mcp_apps = false
exec_permission_approvals = false
experimental_use_unified_exec_tool = false
hooks = false
image_generation = false
imagegenext = false
in_app_browser = false
in_app_local_automation = false
js_repl = false
js_repl_tools_only = false
mcp_refresh_reason_telemetry = false
memories = false
memory_tool = false
multi_agent = false
multi_agent_mode = false
multi_agent_v2 = false
omit_app_server_notification_media = true
omit_skill_descriptions = true
plugin_discovery_prefetch = false
plugin_hooks = false
plugin_sharing = false
plugins = false
recommended_plugins = false
remote_plugin = false
request_permissions = false
request_permissions_tool = false
request_rule = false
runtime_metrics = false
search_tool = false
send_async_message = false
shell_snapshot = false
shell_tool = false
shell_zsh_fork = false
skill_catalog_deltas = false
skill_env_var_dependency_prompt = false
skill_mcp_dependency_install = false
skill_search = false
skip_host_skill_discovery = true
standalone_web_search = false
statsig_gates = false
tool_search = false
tool_suggest = false
unified_exec = false
view_image = false
wake_on_agent_messages = false
web_search = false
web_search_cached = false
web_search_indexed_default = false
web_search_request = false
write_stdin_approval = false

[history]
persistence = "none"

[analytics]
enabled = false

[feedback]
enabled = false

[otel]
exporter = "none"
log_agent_responses = false
log_user_prompt = false
metrics_exporter = "none"
trace_exporter = "none"

[memories]
dedicated_tools = false
generate_memories = false
use_memories = false

[agents]
enabled = false

[apps._default]
destructive_enabled = false
enabled = false
open_world_enabled = false

[plugins._default]
enabled = false

[skills]
include_instructions = false

[skills.bundled]
enabled = false

[tui]
notifications = false

[browser_use]
allow_history_access = false

[computer_use]
default_app_access = "deny"
`)
	fmt.Fprintf(&b, `
[mcp_servers.fazai]
args = ["mcp"]
command = %s
enabled = true
env = { FAZAI_SOCKET = %s, FAZAI_MCP_SESSION = %s }
omit_tools_from = ["code_mode", "deferred"]
required = true
startup_readiness = "connection"
tool_timeout_sec = %.1f
`, qExe, qSocket, qCapability, codexMCPTimeoutSec)
	return b.String(), nil
}

// writeCodexConfig creates config.toml exclusively with mode 0600 and verifies the resulting
// regular file before returning. The caller's private directory cleanup removes it on error.
func writeCodexConfig(path, mcpExe, socket, capability string) error {
	content, err := codexConfigTOML(mcpExe, socket, capability)
	if err != nil {
		return fmt.Errorf("build Codex config: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create Codex config: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("secure Codex config: %w", err)
	}
	if _, err := io.WriteString(f, content); err != nil {
		_ = f.Close()
		return fmt.Errorf("write Codex config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close Codex config: %w", err)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("verify Codex config: %w", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return fmt.Errorf("Codex config has mode %v, want regular 0600", st.Mode())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("Codex config owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("Codex config is owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return nil
}
