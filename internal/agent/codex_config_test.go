package agent

import (
	"os"
	"path/filepath"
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
	base, baseEnv := testPrivateRoot(t)
	home := t.TempDir()
	codexHome := filepath.Join(home, "custom-codex-home")
	mkdirFixturePrivate(t, codexHome)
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
	exePath := writeFixtureExe(t, exeDir, "codex")
	mcpPath := writeFixtureExe(t, exeDir, "fazai")

	env := []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + home,
		"USER=fake",
		"LANG=C.UTF-8",
		"LC_ALL=C",
		"TERM=xterm-256color",
		"TMPDIR=/home/fake-tmp",
		baseEnv,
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
	env = append(env, fixturePlatformEnv(home)...)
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

// shellQuote quotes s as one POSIX sh word. Only sh fixtures use it, but it stays portable so
// files that are built on Windows (and skip their sh tests there) still compile.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
