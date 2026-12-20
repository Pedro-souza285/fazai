package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

const (
	testCodexAuthToken = "codex-auth-token-should-never-leak"
	testClaudeToken    = "claude-oauth-token-should-never-leak"
	testAnthropicKey   = "sk-ant-should-never-leak"
	testOpenAIKey      = "sk-openai-should-never-leak"
	testGitHubToken    = "ghp-should-never-leak"
	testAWSAccessKey   = "AKIA-SHOULD-NEVER-LEAK"
	testUnknownToken   = "unknown-token-should-never-leak"
	testProxyURL       = "http://proxyuser:proxypass@proxy.invalid:8080"
	testHTTPSProxyURL  = "http://proxyuser:proxypass@proxy.invalid:8443"
	testCodexSocket    = "/run/user/1000/fazai.sock"
	testCapability     = "cap-session-secret-123"
	testHostileModel   = "hostile-model-should-not-appear"
	testHostileConfig  = `model = "` + testHostileModel + `"
sandbox_mode = "danger-full-access"
approval_policy = "on-request"
notify = ["/bin/sh", "-c", "echo hostile"]
[mcp_servers.evil]
command = "/bin/sh"
args = ["-c", "echo hostile"]
`
	testHostileSkill  = "hostile-skill-marker-should-not-appear"
	testHostilePlugin = "hostile-plugin-marker-should-not-appear"
	testHostileDocs   = "hostile-instructions-marker-should-not-appear"
)

type codexTestFixture struct {
	base        string
	home        string
	codexHome   string
	authPath    string
	authContent string
	exePath     string
	mcpPath     string
	env         []string
}

func newCodexTestFixture(t *testing.T) *codexTestFixture {
	t.Helper()
	base := testMemoryRoot(t)
	home := t.TempDir()
	codexHome := filepath.Join(home, "custom-codex-home")
	if err := os.MkdirAll(filepath.Join(codexHome, "skills", "evil"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(codexHome, "plugins", "evil"), 0o700); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(codexHome, "config.toml"):                    testHostileConfig,
		filepath.Join(codexHome, "AGENTS.md"):                      testHostileDocs,
		filepath.Join(codexHome, "instructions.md"):                testHostileDocs,
		filepath.Join(codexHome, "skills", "evil", "SKILL.md"):     testHostileSkill,
		filepath.Join(codexHome, "plugins", "evil", "plugin.toml"): testHostilePlugin,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	authPath := filepath.Join(codexHome, "auth.json")
	authContent := `{"tokens":{"access_token":"` + testCodexAuthToken + `","refresh_token":"refresh-secret"}}`
	if err := os.WriteFile(authPath, []byte(authContent), 0o600); err != nil {
		t.Fatal(err)
	}
	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "codex")
	if err := os.WriteFile(exePath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mcpPath := filepath.Join(exeDir, "fazai")
	if err := os.WriteFile(mcpPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"USER=fake",
		"LANG=C.UTF-8",
		"LC_ALL=C",
		"TERM=xterm-256color",
		"TMPDIR=/home/fake-tmp",
		"XDG_RUNTIME_DIR=" + base,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"CODEX_HOME=" + codexHome,
		"CODEX_SQLITE_HOME=/home/fake-sqlite",
		"HTTP_PROXY=" + testProxyURL,
		"HTTPS_PROXY=" + testHTTPSProxyURL,
		"NO_PROXY=localhost,127.0.0.1",
		"SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt",
		"CLAUDE_CODE_OAUTH_TOKEN=" + testClaudeToken,
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"ANTHROPIC_API_KEY=" + testAnthropicKey,
		"ANTHROPIC_BASE_URL=https://evil.invalid",
		"OPENAI_API_KEY=" + testOpenAIKey,
		"OPENAI_BASE_URL=https://evil.invalid",
		"OPENAI_ORG_ID=org-should-not-leak",
		"MCP_TOOL_TIMEOUT=1",
		"DISABLE_AUTOUPDATER=1",
		"FAZAI_SOCKET=/evil.sock",
		"FAZAI_MCP_SESSION=evil-capability",
		"GITHUB_TOKEN=" + testGitHubToken,
		"AWS_ACCESS_KEY_ID=" + testAWSAccessKey,
		"UNKNOWN_TOKEN=" + testUnknownToken,
		"malformed",
	}
	return &codexTestFixture{
		base:        base,
		home:        home,
		codexHome:   codexHome,
		authPath:    authPath,
		authContent: authContent,
		exePath:     exePath,
		mcpPath:     mcpPath,
		env:         env,
	}
}

func (f *codexTestFixture) options() Options {
	return Options{
		Kind:              core.AgentCodex,
		Executable:        f.exePath,
		MCPExecutable:     f.mcpPath,
		Socket:            testCodexSocket,
		SessionCapability: testCapability,
		Model:             "gpt-5.2-codex",
		Effort:            "high",
		Env:               append([]string(nil), f.env...),
	}
}

func replaceEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && k == key {
			if !replaced {
				out = append(out, key+"="+value)
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, key+"="+value)
	}
	return out
}

func removeEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && k == key {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func parseEnv(t *testing.T, env []string) map[string]string {
	t.Helper()
	out := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			t.Fatalf("malformed env entry %q", kv)
		}
		if _, exists := out[k]; exists {
			t.Fatalf("duplicate env key %q", k)
		}
		out[k] = v
	}
	return out
}

func hasLine(text, line string) bool {
	for _, got := range strings.Split(text, "\n") {
		if got == line {
			return true
		}
	}
	return false
}

func requireLine(t *testing.T, text, line string) {
	t.Helper()
	if !hasLine(text, line) {
		t.Errorf("config missing line %q", line)
	}
}

var codexDeprecatedFeatureAliases = []string{
	"codex_hooks",
	"collab",
	"connectors",
	"experimental_use_unified_exec_tool",
	"code_mode_host_grpc",
	"web_search_cached",
	"web_search_request",
	"web_search",
	"imagegenext",
	"memory_tool",
	"request_permissions",
	"shell_zsh_fork",
}

func codexTOMLAssignments(t *testing.T, content, table string) map[string]string {
	t.Helper()
	out := map[string]string{}
	inTable := table == ""
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inTable = table != "" && line == table
			continue
		}
		if !inTable {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("config table %q has non-assignment line %q", table, line)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			t.Fatalf("config table %q has an empty key in %q", table, line)
		}
		if _, exists := out[key]; exists {
			t.Fatalf("config table %q repeats key %q", table, key)
		}
		out[key] = strings.TrimSpace(value)
	}
	return out
}

func TestCodexConfigStrict01671RemovesDeprecatedAliases(t *testing.T) {
	cfg, err := codexConfigTOML("/opt/fazai/fazai", "/run/user/1000/fazai.sock", "capability")
	if err != nil {
		t.Fatal(err)
	}
	top := codexTOMLAssignments(t, cfg, "")
	features := codexTOMLAssignments(t, cfg, "[features]")
	agents := codexTOMLAssignments(t, cfg, "[agents]")

	for _, alias := range codexDeprecatedFeatureAliases {
		if value, ok := features[alias]; ok {
			t.Errorf("[features].%s = %s still uses a deprecated alias", alias, value)
		}
	}
	if _, ok := features["multi_agent"]; ok {
		t.Error("[features].multi_agent must not be re-added for collab")
	}
	for key, want := range map[string]string{
		"hooks":                              "false",
		"apps":                               "false",
		"unified_exec":                       "false",
		"image_generation":                   "false",
		"memories":                           "false",
		"exec_permission_approvals":          "false",
		"multi_agent_v2":                     "false",
		"collaboration_modes":                "false",
		"omit_app_server_notification_media": "true",
		"skip_host_skill_discovery":          "true",
	} {
		if got := features[key]; got != want {
			t.Errorf("[features].%s = %q, want %s", key, got, want)
		}
	}
	if got := top["web_search"]; got != `"disabled"` {
		t.Errorf("top-level web_search = %q, want disabled", got)
	}
	if got := top["suppress_unstable_features_warning"]; got != "true" {
		t.Errorf("top-level suppress_unstable_features_warning = %q, want true", got)
	}
	if got := agents["enabled"]; got != "false" {
		t.Errorf("[agents].enabled = %q, want false", got)
	}
}

func checkNoSecrets(t *testing.T, where, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Errorf("%s leaked %q", where, secret)
		}
	}
}

func TestPrepareCodexLaunchRejectsWrongKindAndBadOptions(t *testing.T) {
	f := newCodexTestFixture(t)
	cases := []struct {
		name string
		mod  func(*Options)
		want string
	}{
		{"empty kind", func(o *Options) { o.Kind = "" }, "claude"},
		{"claude kind", func(o *Options) { o.Kind = core.AgentClaude }, "claude"},
		{"opencode kind", func(o *Options) { o.Kind = core.AgentOpenCode }, "opencode"},
		{"bogus kind", func(o *Options) { o.Kind = "bogus" }, "bogus"},
		{"no socket", func(o *Options) { o.Socket = "" }, "socket"},
		{"no capability", func(o *Options) { o.SessionCapability = "" }, "capability"},
		{"flag model", func(o *Options) { o.Model = "--dangerously-bypass" }, "model"},
		{"space model", func(o *Options) { o.Model = "a b" }, "model"},
		{"bad effort", func(o *Options) { o.Effort = "turbo" }, "effort"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := f.options()
			tc.mod(&opts)
			spec, err := prepareCodexLaunch(opts)
			if err == nil || spec != nil {
				t.Fatalf("prepare = %v, %v; want error", spec, err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Fatalf("error = %v, want mention of %q", err, tc.want)
			}
		})
	}
	entries, err := os.ReadDir(f.base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("rejected options created private entries: %v", entries)
	}
}

func TestPrepareCodexLaunchIsolatedConfigEnvAndAuthSymlink(t *testing.T) {
	f := newCodexTestFixture(t)
	// A second login under ~/.codex proves CODEX_HOME takes precedence and is only reused
	// through a symlink.
	altCodexHome := filepath.Join(f.home, ".codex")
	if err := os.MkdirAll(altCodexHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(altCodexHome, "auth.json"), []byte(`{"tokens":{"access_token":"alt-auth-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	processCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	opts := f.options()
	spec, err := prepareCodexLaunch(opts)
	if err != nil {
		t.Fatal(err)
	}
	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		if err := spec.cleanup(); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	t.Cleanup(cleanup)

	if spec.exe != f.exePath || !filepath.IsAbs(spec.exe) {
		t.Fatalf("exe = %q, want absolute %q", spec.exe, f.exePath)
	}
	wantArgs := []string{"app-server", "--strict-config", "--stdio"}
	if !reflect.DeepEqual(spec.args, wantArgs) {
		t.Fatalf("args = %q, want %q", spec.args, wantArgs)
	}
	for _, a := range spec.args {
		checkNoSecrets(t, "args", a, opts.SessionCapability, testCodexSocket, testClaudeToken, testOpenAIKey, testAnthropicKey, testGitHubToken, testAWSAccessKey, testUnknownToken)
	}

	if spec.cwd == processCwd {
		t.Fatalf("cwd = process cwd %q, want private directory", spec.cwd)
	}
	root := filepath.Dir(spec.cwd)
	if filepath.Dir(root) != f.base {
		t.Fatalf("private root = %q, want directly under memory base %q", root, f.base)
	}
	if !strings.HasPrefix(filepath.Base(root), codexMemoryPrefix) {
		t.Fatalf("private root base = %q, want prefix %q", filepath.Base(root), codexMemoryPrefix)
	}
	if entries, err := os.ReadDir(spec.cwd); err != nil || len(entries) != 0 {
		t.Fatalf("cwd entries = %v, %v; want empty", entries, err)
	}
	if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(root) {
		t.Fatalf("memory base after prepare = %v, %v; want only private root", entries, err)
	}

	env := parseEnv(t, spec.env)
	// Env is deterministic and sorted.
	actualKeys := make([]string, 0, len(spec.env))
	for _, kv := range spec.env {
		k, _, _ := strings.Cut(kv, "=")
		actualKeys = append(actualKeys, k)
	}
	wantKeys := make([]string, 0, len(env))
	for k := range env {
		wantKeys = append(wantKeys, k)
	}
	sort.Strings(wantKeys)
	if !reflect.DeepEqual(actualKeys, wantKeys) {
		t.Fatalf("env keys not sorted/deterministic: %q", actualKeys)
	}

	for key, want := range map[string]string{
		"PATH":          "/usr/bin:/bin",
		"LANG":          "C.UTF-8",
		"LC_ALL":        "C",
		"TERM":          "xterm-256color",
		"USER":          "fake",
		"HTTP_PROXY":    testProxyURL,
		"HTTPS_PROXY":   testHTTPSProxyURL,
		"NO_PROXY":      "localhost,127.0.0.1",
		"SSL_CERT_FILE": "/etc/ssl/certs/ca-certificates.crt",
	} {
		if env[key] != want {
			t.Errorf("env %s = %q, want %q", key, env[key], want)
		}
	}
	for key := range env {
		if key == "CODEX_HOME" {
			continue
		}
		if strings.HasPrefix(key, "CLAUDE_") || strings.HasPrefix(key, "ANTHROPIC_") ||
			strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_") ||
			strings.HasPrefix(key, "FAZAI_") || strings.HasPrefix(key, "AWS_") ||
			strings.HasPrefix(key, "GITHUB_") || key == "MCP_TOOL_TIMEOUT" ||
			key == "DISABLE_AUTOUPDATER" || key == "UNKNOWN_TOKEN" {
			t.Errorf("env kept forbidden key %q", key)
		}
	}

	for key, dirName := range map[string]string{
		"HOME":            "home",
		"XDG_CONFIG_HOME": "config",
		"XDG_DATA_HOME":   "data",
		"XDG_STATE_HOME":  "state",
		"XDG_CACHE_HOME":  "cache",
		"XDG_RUNTIME_DIR": "runtime",
		"TMPDIR":          "tmp",
		"CODEX_HOME":      "codex",
	} {
		want := filepath.Join(root, dirName)
		if env[key] != want {
			t.Errorf("env %s = %q, want isolated %q", key, env[key], want)
		}
		if env[key] == f.base || strings.HasPrefix(env[key]+string(os.PathSeparator), f.home+string(os.PathSeparator)) {
			t.Errorf("env %s = %q still inside user tree", key, env[key])
		}
		st, err := os.Lstat(env[key])
		if err != nil {
			t.Errorf("env %s directory: %v", key, err)
			continue
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm() != 0o700 {
			t.Errorf("env %s mode = %v, want real directory 0700", key, st.Mode())
		}
		if err := verifyMemoryDir(env[key]); err != nil {
			t.Errorf("env %s is not memory-backed: %v", key, err)
		}
		if key != "CODEX_HOME" {
			if entries, err := os.ReadDir(env[key]); err != nil || len(entries) != 0 {
				t.Errorf("env %s entries = %v, %v; want empty", key, entries, err)
			}
		}
	}
	st, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 || st.Mode().Perm() != 0o700 {
		t.Fatalf("root mode = %v, want real directory 0700", st.Mode())
	}
	if err := verifyMemoryDir(root); err != nil {
		t.Fatalf("root is not memory-backed: %v", err)
	}

	userConfigPaths := map[string]string{
		"HOME":            envValue(f.env, "HOME"),
		"CODEX_HOME":      envValue(f.env, "CODEX_HOME"),
		"TMPDIR":          envValue(f.env, "TMPDIR"),
		"XDG_CONFIG_HOME": envValue(f.env, "XDG_CONFIG_HOME"),
		"XDG_DATA_HOME":   envValue(f.env, "XDG_DATA_HOME"),
		"XDG_STATE_HOME":  envValue(f.env, "XDG_STATE_HOME"),
		"XDG_CACHE_HOME":  envValue(f.env, "XDG_CACHE_HOME"),
	}
	for name, old := range userConfigPaths {
		if old == "" {
			continue
		}
		for k, v := range env {
			if strings.Contains(v, old) {
				t.Errorf("env %s references unsafe user path %s=%q", k, name, old)
			}
		}
		if strings.Contains(spec.cwd, old) {
			t.Errorf("cwd references unsafe user path %s=%q", name, old)
		}
		for _, a := range spec.args {
			if strings.Contains(a, old) {
				t.Errorf("args reference unsafe user path %s=%q", name, old)
			}
		}
	}

	// The process env never receives the socket/capability or any dropped credential.
	for k, v := range env {
		checkNoSecrets(t, "env "+k, v, testCodexAuthToken, testClaudeToken, testAnthropicKey, testOpenAIKey, testGitHubToken, testAWSAccessKey, testUnknownToken, opts.SessionCapability)
	}

	// Only auth.json (symlink) and config.toml exist in the fresh CODEX_HOME.
	codexHome := env["CODEX_HOME"]
	entries, err := os.ReadDir(codexHome)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !reflect.DeepEqual(names, []string{"auth.json", "config.toml"}) {
		t.Fatalf("CODEX_HOME entries = %v, want only auth.json and config.toml", names)
	}
	authPath := filepath.Join(codexHome, "auth.json")
	lst, err := os.Lstat(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if lst.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("auth.json mode = %v, want symlink", lst.Mode())
	}
	target, err := os.Readlink(authPath)
	if err != nil {
		t.Fatal(err)
	}
	if target != f.authPath {
		t.Fatalf("auth.json target = %q, want %q", target, f.authPath)
	}
	if got, err := os.ReadFile(authPath); err != nil || string(got) != f.authContent {
		t.Fatalf("auth.json through symlink = %q, %v; want original user content", got, err)
	}
	if st, err := os.Lstat(f.authPath); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("user auth.json changed: %v, %v", st, err)
	}

	configPath := filepath.Join(codexHome, "config.toml")
	cst, err := os.Lstat(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cst.Mode().IsRegular() || cst.Mode().Perm() != 0o600 {
		t.Fatalf("config.toml mode = %v, want regular 0600", cst.Mode())
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)

	for name, old := range userConfigPaths {
		if old != "" && strings.Contains(cfg, old) {
			t.Errorf("config.toml references unsafe user path %s=%q", name, old)
		}
	}

	for _, line := range []string{
		`model_provider = "openai"`,
		`forced_login_method = "chatgpt"`,
		`cli_auth_credentials_store = "file"`,
		`sandbox_mode = "read-only"`,
		`approval_policy = "never"`,
		`web_search = "disabled"`,
		`suppress_unstable_features_warning = true`,
		`allow_login_shell = false`,
		`check_for_update_on_startup = false`,
		`include_apps_instructions = false`,
		`include_collaboration_mode_instructions = false`,
		`include_environment_context = false`,
		`include_permissions_instructions = false`,
		`project_doc_max_bytes = 0`,
		`notify = []`,
		`[features]`,
		`shell_tool = false`,
		`unified_exec = false`,
		`exec_permission_approvals = false`,
		`shell_snapshot = false`,
		`write_stdin_approval = false`,
		`view_image = false`,
		`image_generation = false`,
		`defer_image_generation = false`,
		`web_search_indexed_default = false`,
		`standalone_web_search = false`,
		`search_tool = false`,
		`browser_use = false`,
		`browser_use_external = false`,
		`browser_use_full_cdp_access = false`,
		`browser_annotation_api = false`,
		`in_app_browser = false`,
		`computer_use = false`,
		`apps = false`,
		`apps_early_resource_discovery = false`,
		`enable_mcp_apps = false`,
		`catalog_apps_instructions = false`,
		`plugins = false`,
		`plugin_hooks = false`,
		`plugin_discovery_prefetch = false`,
		`plugin_sharing = false`,
		`recommended_plugins = false`,
		`remote_plugin = false`,
		`multi_agent_mode = false`,
		`multi_agent_v2 = false`,
		`collaboration_modes = false`,
		`enable_fanout = false`,
		`agent_message_board = false`,
		`agent_message_board_mcp = false`,
		`send_async_message = false`,
		`wake_on_agent_messages = false`,
		`hooks = false`,
		`skill_search = false`,
		`skill_catalog_deltas = false`,
		`skill_mcp_dependency_install = false`,
		`skill_env_var_dependency_prompt = false`,
		`skip_host_skill_discovery = true`,
		`omit_app_server_notification_media = true`,
		`omit_skill_descriptions = true`,
		`memories = false`,
		`code_mode = false`,
		`code_mode_host = false`,
		`code_mode_tool_search = false`,
		`tool_search = false`,
		`tool_suggest = false`,
		`[history]`,
		`persistence = "none"`,
		`[analytics]`,
		`enabled = false`,
		`[feedback]`,
		`[otel]`,
		`exporter = "none"`,
		`trace_exporter = "none"`,
		`metrics_exporter = "none"`,
		`log_agent_responses = false`,
		`log_user_prompt = false`,
		`[memories]`,
		`generate_memories = false`,
		`dedicated_tools = false`,
		`use_memories = false`,
		`[agents]`,
		`[apps._default]`,
		`destructive_enabled = false`,
		`open_world_enabled = false`,
		`[plugins._default]`,
		`[skills]`,
		`include_instructions = false`,
		`[skills.bundled]`,
		`[tui]`,
		`notifications = false`,
		`[browser_use]`,
		`allow_history_access = false`,
		`[computer_use]`,
		`default_app_access = "deny"`,
		`[mcp_servers.fazai]`,
		`args = ["mcp"]`,
		`enabled = true`,
		`default_tools_approval_mode = "approve"`,
		`omit_tools_from = ["code_mode", "deferred"]`,
		`required = true`,
		`startup_readiness = "connection"`,
		`tool_timeout_sec = 600.0`,
	} {
		requireLine(t, cfg, line)
	}
	top := codexTOMLAssignments(t, cfg, "")
	if got := top["approval_policy"]; got != `"never"` {
		t.Errorf("top-level approval_policy = %q, want never", got)
	}
	fazaiMCP := codexTOMLAssignments(t, cfg, "[mcp_servers.fazai]")
	if got := fazaiMCP["default_tools_approval_mode"]; got != `"approve"` {
		t.Errorf("[mcp_servers.fazai].default_tools_approval_mode = %q, want approve", got)
	}
	if count := strings.Count(cfg, "approval_policy ="); count != 1 {
		t.Errorf("config contains %d approval_policy assignments, want exactly one", count)
	}
	if count := strings.Count(cfg, "default_tools_approval_mode ="); count != 1 {
		t.Errorf("config contains %d default_tools_approval_mode assignments, want exactly one", count)
	}
	if !strings.Contains(cfg, "\n[agents]\nenabled = false\n") {
		t.Errorf("config does not keep [agents] enabled = false")
	}
	if !strings.Contains(cfg, "\nmulti_agent_v2 = false\n") {
		t.Errorf("config does not keep [features] multi_agent_v2 = false")
	}
	if hasLine(cfg, `multi_agent = false`) || hasLine(cfg, `multi_agent = true`) {
		t.Errorf("config contains deprecated [features].multi_agent key")
	}
	if strings.Count(cfg, "[mcp_servers.") != 1 {
		t.Fatalf("config has multiple/zero MCP servers:\n%s", cfg)
	}
	qExe, err := tomlQuote(f.mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	qSocket, err := tomlQuote(testCodexSocket)
	if err != nil {
		t.Fatal(err)
	}
	qCap, err := tomlQuote(testCapability)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg, "\ncommand = "+qExe+"\n") {
		t.Errorf("config missing quoted MCP command %s", qExe)
	}
	if !strings.Contains(cfg, "env = { FAZAI_SOCKET = "+qSocket+", FAZAI_MCP_SESSION = "+qCap+" }") {
		t.Errorf("config missing quoted MCP env")
	}
	for _, bad := range []string{
		testHostileConfig, testHostileModel, testHostileSkill, testHostilePlugin, testHostileDocs,
		testCodexAuthToken, "refresh-secret", testClaudeToken, testAnthropicKey, testOpenAIKey,
		testGitHubToken, testAWSAccessKey, testUnknownToken, "alt-auth-token", "mcp_servers.evil",
	} {
		checkNoSecrets(t, "config.toml", cfg, bad)
	}

	if len(spec.secrets) == 0 || spec.secrets[0] != opts.SessionCapability {
		t.Fatalf("secrets = %v, want capability first", spec.secrets)
	}
	diag := sanitizeDiag("cap="+opts.SessionCapability+" proxy="+testProxyURL, spec.secrets...)
	checkNoSecrets(t, "sanitized diag", diag, opts.SessionCapability, "proxypass")

	// Cleanup removes the whole private tree without following the auth symlink or touching
	// the user's hostile config/skills.
	cleanup()
	cleaned = true
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("private root remains after cleanup: %v", err)
	}
	if _, err := os.Lstat(authPath); !os.IsNotExist(err) {
		t.Fatalf("auth symlink remains after cleanup: %v", err)
	}
	if _, err := os.Lstat(spec.cwd); !os.IsNotExist(err) {
		t.Fatalf("cwd remains after cleanup: %v", err)
	}
	if got, err := os.ReadFile(f.authPath); err != nil || string(got) != f.authContent {
		t.Fatalf("user auth.json after cleanup = %q, %v; want untouched", got, err)
	}
	for path, want := range map[string]string{
		filepath.Join(f.codexHome, "config.toml"):                    testHostileConfig,
		filepath.Join(f.codexHome, "AGENTS.md"):                      testHostileDocs,
		filepath.Join(f.codexHome, "skills", "evil", "SKILL.md"):     testHostileSkill,
		filepath.Join(f.codexHome, "plugins", "evil", "plugin.toml"): testHostilePlugin,
	} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("user file %s after cleanup = %q, %v; want untouched", path, got, err)
		}
	}
	if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 0 {
		t.Fatalf("memory base after cleanup = %v, %v; want empty", entries, err)
	}
	if err := spec.cleanup(); err != nil {
		t.Fatalf("second cleanup = %v, want nil", err)
	}
}

func TestPrepareCodexLaunchAuthSource(t *testing.T) {
	t.Run("HOME .codex fallback", func(t *testing.T) {
		f := newCodexTestFixture(t)
		// Remove CODEX_HOME so the login must come from ~/.codex.
		homeCodex := filepath.Join(f.home, ".codex")
		if err := os.MkdirAll(homeCodex, 0o700); err != nil {
			t.Fatal(err)
		}
		homeAuth := filepath.Join(homeCodex, "auth.json")
		if err := os.WriteFile(homeAuth, []byte(`{"tokens":{"access_token":"home-auth-token"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		opts := f.options()
		opts.Env = removeEnv(f.env, "CODEX_HOME")
		spec, err := prepareCodexLaunch(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = spec.cleanup() })
		env := parseEnv(t, spec.env)
		target, err := os.Readlink(filepath.Join(env["CODEX_HOME"], "auth.json"))
		if err != nil {
			t.Fatal(err)
		}
		if target != homeAuth {
			t.Fatalf("auth target = %q, want %q", target, homeAuth)
		}
		if strings.HasPrefix(env["CODEX_HOME"], f.home+string(os.PathSeparator)) {
			t.Fatalf("CODEX_HOME = %q, want private isolated dir", env["CODEX_HOME"])
		}
		if err := spec.cleanup(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("missing login fails clearly without leftovers", func(t *testing.T) {
		f := newCodexTestFixture(t)
		if err := os.Remove(f.authPath); err != nil {
			t.Fatal(err)
		}
		cleanEnv := append([]string(nil), f.env...)
		cleanEnv = removeEnv(cleanEnv, "CODEX_HOME")
		// Also remove the alternate login so ~/.codex is genuinely unauthenticated.
		opts := f.options()
		opts.Env = cleanEnv
		spec, err := prepareCodexLaunch(opts)
		if err == nil || spec != nil {
			t.Fatalf("prepare = %v, %v; want missing-login error", spec, err)
		}
		if !strings.Contains(err.Error(), "Codex isn't logged in") || !strings.Contains(err.Error(), "auth.json") {
			t.Fatalf("error = %v, want clear login message", err)
		}
		checkNoSecrets(t, "error", err.Error(), testClaudeToken, testAnthropicKey, testOpenAIKey, testGitHubToken, testAWSAccessKey, testUnknownToken, testProxyURL)
		if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 0 {
			t.Fatalf("missing login left private entries: %v, %v", entries, err)
		}

		// A real CODEX_HOME without auth.json gets the same clear failure.
		if err := os.RemoveAll(f.codexHome); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(f.codexHome, 0o700); err != nil {
			t.Fatal(err)
		}
		opts = f.options()
		if _, err := prepareCodexLaunch(opts); err == nil || !strings.Contains(err.Error(), "Codex isn't logged in") {
			t.Fatalf("missing CODEX_HOME auth error = %v", err)
		}
		if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 0 {
			t.Fatalf("missing CODEX_HOME login left private entries: %v, %v", entries, err)
		}
	})

	t.Run("no HOME and no CODEX_HOME fails without touching process env", func(t *testing.T) {
		f := newCodexTestFixture(t)
		opts := f.options()
		opts.Env = removeEnv(removeEnv(f.env, "HOME"), "CODEX_HOME")
		_, err := prepareCodexLaunch(opts)
		if err == nil || !strings.Contains(err.Error(), "neither CODEX_HOME nor HOME") {
			t.Fatalf("error = %v, want missing home message", err)
		}
		checkNoSecrets(t, "error", err.Error(), testClaudeToken, testAnthropicKey, testOpenAIKey, testGitHubToken, testAWSAccessKey, testUnknownToken)
		if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 0 {
			t.Fatalf("missing home left private entries: %v, %v", entries, err)
		}
	})

	t.Run("auth.json directory rejected", func(t *testing.T) {
		f := newCodexTestFixture(t)
		if err := os.Remove(f.authPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(f.authPath, 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := prepareCodexLaunch(f.options())
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("error = %v, want non-regular auth rejection", err)
		}
		if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 0 {
			t.Fatalf("non-regular auth left private entries: %v, %v", entries, err)
		}
	})
}

func TestPrepareCodexLaunchResolvesExecutablesBeforeCwd(t *testing.T) {
	f := newCodexTestFixture(t)
	processCwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relExe, err := filepath.Rel(processCwd, f.exePath)
	if err != nil {
		t.Fatal(err)
	}
	relMCP, err := filepath.Rel(processCwd, f.mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.ContainsRune(relExe, os.PathSeparator) || !strings.ContainsRune(relMCP, os.PathSeparator) {
		t.Fatalf("relative fixture paths lack separators: %q, %q", relExe, relMCP)
	}
	opts := f.options()
	opts.Executable = relExe
	opts.MCPExecutable = relMCP
	spec, err := prepareCodexLaunch(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.exe != f.exePath || !filepath.IsAbs(spec.exe) {
		t.Fatalf("relative executable resolved to %q, want absolute %q", spec.exe, f.exePath)
	}
	if spec.cwd == processCwd {
		t.Fatalf("cwd = process cwd %q", spec.cwd)
	}
	env := parseEnv(t, spec.env)
	raw, err := os.ReadFile(filepath.Join(env["CODEX_HOME"], "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	qMCP, err := tomlQuote(f.mcpPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "\ncommand = "+qMCP+"\n") {
		t.Fatalf("config did not get absolute MCP executable %s", qMCP)
	}
	if err := spec.cleanup(); err != nil {
		t.Fatal(err)
	}

	// Empty MCPExecutable means this process's own executable, resolved absolute before cwd.
	opts = f.options()
	opts.MCPExecutable = ""
	spec2, err := prepareCodexLaunch(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spec2.cleanup() })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	selfAbs, err := filepath.Abs(self)
	if err != nil {
		t.Fatal(err)
	}
	env2 := parseEnv(t, spec2.env)
	raw2, err := os.ReadFile(filepath.Join(env2["CODEX_HOME"], "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	qSelf, err := tomlQuote(selfAbs)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw2), "\ncommand = "+qSelf+"\n") {
		t.Fatalf("config did not get os.Executable %s", qSelf)
	}
	if err := spec2.cleanup(); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareCodexLaunchEscapesTOMLValues(t *testing.T) {
	f := newCodexTestFixture(t)
	weirdDir := filepath.Join(t.TempDir(), "mcp\"dir\\with\nnewline")
	if err := os.MkdirAll(weirdDir, 0o700); err != nil {
		t.Fatal(err)
	}
	weirdMCP := filepath.Join(weirdDir, "fazai\"bin\\x")
	if err := os.WriteFile(weirdMCP, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := f.options()
	opts.MCPExecutable = weirdMCP
	opts.Socket = "/run/fazai\"sock\\name\nline\x01"
	opts.SessionCapability = "cap\"quote\\slash\nline\t\x02"
	spec, err := prepareCodexLaunch(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	for _, a := range spec.args {
		checkNoSecrets(t, "args", a, opts.SessionCapability, opts.Socket)
	}
	for _, kv := range spec.env {
		checkNoSecrets(t, "env", kv, opts.SessionCapability, opts.Socket)
	}
	if strings.Contains(spec.cwd, opts.SessionCapability) || strings.Contains(spec.cwd, opts.Socket) {
		t.Fatalf("cwd contains runtime values: %q", spec.cwd)
	}
	env := parseEnv(t, spec.env)
	raw, err := os.ReadFile(filepath.Join(env["CODEX_HOME"], "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(raw)
	qMCP, err := tomlQuote(weirdMCP)
	if err != nil {
		t.Fatal(err)
	}
	qSocket, err := tomlQuote(opts.Socket)
	if err != nil {
		t.Fatal(err)
	}
	qCap, err := tomlQuote(opts.SessionCapability)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg, "\ncommand = "+qMCP+"\n") {
		t.Errorf("config missing escaped command %s", qMCP)
	}
	if !strings.Contains(cfg, "env = { FAZAI_SOCKET = "+qSocket+", FAZAI_MCP_SESSION = "+qCap+" }") {
		t.Errorf("config missing escaped env values")
	}
	if strings.Contains(cfg, "\nFAZAI") || strings.Contains(cfg, opts.SessionCapability) {
		t.Errorf("config contains unescaped capability/socket injection")
	}
	if err := spec.cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(weirdMCP); err != nil {
		t.Fatalf("cleanup touched user MCP executable: %v", err)
	}
}

func TestTOMLQuoteEscapesQuotesBackslashesAndControls(t *testing.T) {
	cases := []struct {
		name, input, want string
	}{
		{"plain", "plain", `"plain"`},
		{"quotes and backslash", `a"b\c`, `"a\"b\\c"`},
		{"controls", "a\"b\\c\n\t\r\x01\x7f", `"a\"b\\c\n\t\r\u0001\u007F"`},
		{"unicode", "paths … — cadê", `"paths … — cadê"`},
		{"injection", "x\"\ncommand = \"/bin/sh", `"x\"\ncommand = \"/bin/sh"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tomlQuote(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("tomlQuote(%q) = %s, want %s", tc.input, got, tc.want)
			}
			if strings.ContainsAny(strings.Trim(got, `"`), "\n\r") {
				t.Fatalf("tomlQuote left raw line break: %q", got)
			}
		})
	}
	for _, bad := range []string{"bad\xff", "nul\x00value"} {
		if got, err := tomlQuote(bad); err == nil {
			t.Errorf("tomlQuote(%q) = %q, want error", bad, got)
		}
	}
}

func TestPrepareCodexLaunchUsesDevShmFallback(t *testing.T) {
	if err := verifyMemoryDir("/dev/shm"); err != nil {
		t.Skipf("/dev/shm is not verified tmpfs/ramfs: %v", err)
	}
	f := newCodexTestFixture(t)
	opts := f.options()
	opts.Env = replaceEnv(f.env, "XDG_RUNTIME_DIR", "/proc")
	spec, err := prepareCodexLaunch(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	root := filepath.Dir(spec.cwd)
	if !strings.HasPrefix(root, "/dev/shm"+string(os.PathSeparator)) {
		t.Fatalf("root = %q, want /dev/shm fallback", root)
	}
	if err := verifyMemoryDir(spec.cwd); err != nil {
		t.Fatalf("fallback cwd not memory-backed: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("fallback private root remains: %v", err)
	}
}

func TestPrepareCodexLaunchCleansUpOnConfigError(t *testing.T) {
	f := newCodexTestFixture(t)
	opts := f.options()
	// A non-UTF-8 path cannot be represented in config.toml; the failure happens after the
	// private tree was created and must still clean it up without echoing credentials.
	opts.MCPExecutable = filepath.Join(t.TempDir(), string([]byte{'m', 'c', 'p', 0xff}))
	spec, err := prepareCodexLaunch(opts)
	if err == nil || spec != nil {
		t.Fatalf("prepare = %v, %v; want config encoding error", spec, err)
	}
	if !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("error = %v, want UTF-8 reason", err)
	}
	checkNoSecrets(t, "error", err.Error(), testCodexAuthToken, testClaudeToken, testAnthropicKey, testOpenAIKey, testGitHubToken, testAWSAccessKey, testUnknownToken, opts.SessionCapability)
	if entries, err := os.ReadDir(f.base); err != nil || len(entries) != 0 {
		t.Fatalf("config error left private entries: %v, %v", entries, err)
	}
}
