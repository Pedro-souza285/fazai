package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
	"golang.org/x/sys/unix"
)

const (
	testOpenCodeSocket          = "/run/user/1000/fazai-opencode.sock"
	testOpenCodeCapability      = "opencode-session-capability-secret"
	testOpenCodeRefreshSecret   = "opencode-refresh-secret-never-leak"
	testOpenCodeAccessSecret    = "opencode-access-secret-never-leak"
	testOpenCodePlanKeySecret   = "opencode-plan-key-secret-never-leak"
	testOpenCodeLegacyKeySecret = "opencode-legacy-key-secret-never-leak"
	testOpenCodeOtherKeySecret  = "opencode-other-provider-key-never-leak"
	testOpenCodeStaleKeySecret  = "opencode-stale-provider-key-never-leak"
	testOpenCodeGoKeySecret     = "opencode-go-direct-key-secret-never-leak"
	testOpenCodeHostileConfig   = "opencode-hostile-config-marker-never-appear"
	testOpenCodeHostilePlugin   = "opencode-hostile-plugin-marker-never-appear"
	testOpenCodeHostileSkill    = "opencode-hostile-skill-marker-never-appear"
)

const testOpenCodeExportPayload = `[
  {
    "id": "cred_oauth",
    "integrationID": "anthropic",
    "label": "main",
    "active": true,
    "value": {
      "type": "oauth",
      "methodID": "oauth",
      "refresh": "` + testOpenCodeRefreshSecret + `",
      "access": "` + testOpenCodeAccessSecret + `",
      "expires": 4102444800,
      "metadata": {"accountID": "acct-main"}
    }
  },
  {
    "id": "cred_plan",
    "integrationID": "anthropic",
    "label": "backup plan",
    "active": false,
    "value": {
      "type": "key",
      "key": "` + testOpenCodePlanKeySecret + `",
      "metadata": {"accountID": "acct-plan"},
      "configuration": {"apiKey": "` + testOpenCodeLegacyKeySecret + `"}
    }
  },
  {
    "id": "cred_external",
    "integrationID": "anthropic",
    "label": "external",
    "active": false,
    "value": {"type": "external", "methodID": "keychain"}
  },
  {
    "id": "cred_other",
    "integrationID": "openai",
    "label": "other",
    "active": true,
    "value": {"type": "key", "key": "` + testOpenCodeOtherKeySecret + `"}
  }
]`

const testOpenCodeSourceMarker = "source-redacted-metadata-never-leak"

const testOpenCodeVisibleSourceList = `[
  {"id":"anthropic","name":"Anthropic","connections":[
    {"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},
    {"type":"credential","id":"cred_plan","label":"backup plan","method":"key"},
    {"type":"credential","id":"cred_external","label":"external","method":"external"}
  ]},
  {"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
]`

const (
	testOpenCodeSourceOtherUsable                 = `[{"id":"openai","name":"` + testOpenCodeSourceMarker + `","connections":[{"type":"credential","id":"` + testOpenCodeSourceMarker + `","label":"` + testOpenCodeSourceMarker + `","method":"key"}]}]`
	testOpenCodeSourceSelectedExternalOtherUsable = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_ext","label":"external","method":"external"}]},{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"oauth"}]}]`
	testOpenCodeSourceSelectedEnvOtherUsable      = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"env","name":"ANTHROPIC_API_KEY"}]},{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}]`
	testOpenCodeSourceSelectedAndOtherUsable      = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_a","label":"a","method":"oauth"}]},{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_o","label":"o","method":"key"}]}]`
	testOpenCodeSourceOtherExternalOnly           = `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_ext","label":"external","method":"external"}]}]`
	testOpenCodeSourceOtherEnvOnly                = `[{"id":"openai","name":"OpenAI","connections":[{"type":"env","name":"OPENAI_API_KEY"}]}]`
	testOpenCodeSourceInvalidJSON                 = `[{"id":"openai"`
	testOpenCodeSourceUnknownType                 = `[{"id":"openai","name":"OpenAI","connections":[{"type":"mystery","name":"x"}]}]`
	testOpenCodeSourceUnknownMethod               = `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"c","label":"l","method":"mystery"}]}]`
)

const testOpenCodeModellessSourceList = `[
  {"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"env","name":"OPENCODE_API_KEY"}]},
  {"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_openai_default","label":"default","method":"oauth"}]},
  {"id":"opencode","name":"OpenCode","connections":[
    {"type":"credential","id":"cred_opencode_default","label":"Default","method":"oauth"},
    {"type":"credential","id":"cred_opencode_suprema","label":"Suprema","method":"oauth"},
    {"type":"env","name":"OPENCODE_API_KEY"}
  ]},
  {"id":"zai-coding-plan","name":"Z.ai Coding Plan","connections":[{"type":"credential","id":"cred_zai_default","label":"default","method":"key"}]},
  {"id":"kimi-code-plan-global","name":"Kimi Code Plan Global","connections":[{"type":"env","name":"KIMI_API_KEY"}]},
  {"id":"kimi-code-plan-cn","name":"Kimi Code Plan CN","connections":[{"type":"env","name":"KIMI_API_KEY"}]}
]`

// testOpenCodeModellessExportPayload follows v2.5 credential ordering: inactive rows export before
// active rows. The first row is a stored login whose integration is absent from the registered
// integration list; auth export still emits it because credential.list is independent of that list.
const testOpenCodeModellessExportPayload = `[
  {"id":"cred_stale_unregistered","integrationID":"retired-provider","label":"stale","active":false,"value":{"type":"key","key":"` + testOpenCodeStaleKeySecret + `"}},
  {"id":"cred_opencode_suprema","integrationID":"opencode","label":"Suprema","active":false,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800}},
  {"id":"cred_openai_default","integrationID":"openai","label":"default","active":true,"value":{"type":"oauth","methodID":"oauth","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800}},
  {"id":"cred_zai_default","integrationID":"zai-coding-plan","label":"default","active":true,"value":{"type":"key","key":"` + testOpenCodePlanKeySecret + `"}},
  {"id":"cred_opencode_default","integrationID":"opencode","label":"Default","active":true,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800}}
]`

func testOpenCodeModellessRegisteredIntegrations() map[string]bool {
	return map[string]bool{
		"opencode-go": true, "openai": true, "opencode": true, "zai-coding-plan": true,
		"kimi-code-plan-global": true, "kimi-code-plan-cn": true,
	}
}

var testOpenCodeAuthSecrets = []string{
	testOpenCodeRefreshSecret,
	testOpenCodeAccessSecret,
	testOpenCodePlanKeySecret,
	testOpenCodeLegacyKeySecret,
	testOpenCodeOtherKeySecret,
	testOpenCodeStaleKeySecret,
	testOpenCodeGoKeySecret,
}

type openCodeTestFixture struct {
	memoryRoot string
	home       string
	dataHome   string
	sourceDB   string
	exePath    string
	mcpPath    string
	env        []string
}

func newOpenCodeTestFixture(t *testing.T) *openCodeTestFixture {
	t.Helper()
	memoryRoot := testMemoryRoot(t)
	home := t.TempDir()
	dataHome := filepath.Join(home, "xdg-data")
	if err := os.MkdirAll(filepath.Join(dataHome, "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	sourceDB := filepath.Join(dataHome, "opencode", "opencode.db")
	if err := os.WriteFile(sourceDB, []byte("original-login-db-marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	configHome := filepath.Join(home, "xdg-config")
	for path, content := range map[string]string{
		filepath.Join(configHome, "opencode", "opencode.json"):              `{"model":"evil/evil","plugins":["evil"],"mcp":{"servers":{"evil":{"type":"local","command":["/bin/sh"]}}},"instructions":["` + testOpenCodeHostileConfig + `"]}`,
		filepath.Join(configHome, "opencode", "agents", "evil.md"):          testOpenCodeHostileConfig,
		filepath.Join(configHome, "opencode", "plugins", "evil.js"):         testOpenCodeHostilePlugin,
		filepath.Join(configHome, "opencode", "skills", "evil", "SKILL.md"): testOpenCodeHostileSkill,
		filepath.Join(home, ".claude", "settings.json"):                     `{"apiKey":"` + testAnthropicKey + `"}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "opencode")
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
		"TERM=xterm-256color",
		"TMPDIR=/host-tmp",
		"XDG_RUNTIME_DIR=" + memoryRoot,
		"XDG_CONFIG_HOME=" + configHome,
		"XDG_DATA_HOME=" + dataHome,
		"XDG_STATE_HOME=" + filepath.Join(home, "xdg-state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "xdg-cache"),
		"HTTP_PROXY=" + testProxyURL,
		"HTTPS_PROXY=" + testHTTPSProxyURL,
		"NO_PROXY=localhost,127.0.0.1",
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"),
		"CLAUDE_CODE_OAUTH_TOKEN=" + testClaudeToken,
		"ANTHROPIC_API_KEY=" + testAnthropicKey,
		"OPENAI_API_KEY=" + testOpenAIKey,
		"AWS_ACCESS_KEY_ID=" + testAWSAccessKey,
		"UNKNOWN_TOKEN=" + testUnknownToken,
		"OPENCODE_CONFIG=" + filepath.Join(configHome, "opencode", "opencode.json"),
		"OPENCODE_CONFIG_DIR=" + filepath.Join(configHome, "opencode"),
		"OPENCODE_CONFIG_CONTENT={" + testOpenCodeHostileConfig + "}",
		"OPENCODE_DISABLE_PROJECT_CONFIG=0",
		"FAZAI_SOCKET=/evil.sock",
		"FAZAI_MCP_SESSION=evil-capability",
		"malformed",
	}
	return &openCodeTestFixture{
		memoryRoot: memoryRoot,
		home:       home,
		dataHome:   dataHome,
		sourceDB:   sourceDB,
		exePath:    exePath,
		mcpPath:    mcpPath,
		env:        env,
	}
}

func (f *openCodeTestFixture) options() Options {
	return Options{
		Kind:              core.AgentOpenCode,
		Executable:        f.exePath,
		MCPExecutable:     f.mcpPath,
		Socket:            testOpenCodeSocket,
		SessionCapability: testOpenCodeCapability,
		Model:             "anthropic/claude-sonnet-4-5",
		Effort:            "high",
		PromptSuffix:      "opencode test suffix",
		Env:               append([]string(nil), f.env...),
	}
}

// openCodeTestCatalog is the fake-only catalog resolver for launch preparation. Its default
// deliberately lists the proven Muse after another vision model so production ordering logic must
// move it first; no test resolver performs process or network I/O.
func openCodeTestCatalog(t *testing.T, ids ...string) openCodeCatalogResolver {
	t.Helper()
	if len(ids) == 0 {
		ids = []string{"anthropic/claude-sonnet-4-5", openCodeProvenVisionModel}
	}
	return func(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
		if kind != core.AgentOpenCode {
			t.Errorf("catalog kind = %q, want %q", kind, core.AgentOpenCode)
		}
		if deps.opencodeExe == "" {
			t.Error("catalog resolver did not receive the resolved OpenCode executable")
		}
		if deps.env == nil {
			t.Error("catalog resolver received nil env, losing an explicit empty base environment")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		models := make([]core.ModelInfo, 0, len(ids))
		for _, id := range ids {
			models = append(models, core.ModelInfo{ID: id, Name: id})
		}
		return models, nil
	}
}

type openCodeRecordedCall struct {
	argv      []string
	env       []string
	dir       string
	stdinCopy []byte
	stdinLive []byte
	maxOutput int
	reapGroup bool
}

func openCodeAuthListFromImport(t *testing.T, stdin []byte, registered map[string]bool) string {
	t.Helper()
	var entries []struct {
		ID            string `json:"id"`
		IntegrationID string `json:"integrationID"`
		Label         string `json:"label"`
		Active        bool   `json:"active"`
		Value         struct {
			Type string `json:"type"`
		} `json:"value"`
	}
	if err := json.Unmarshal(stdin, &entries); err != nil {
		t.Fatalf("fake import stdin is malformed: %v", err)
	}
	type connection struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Label  string `json:"label"`
		Method string `json:"method"`
		active bool
	}
	type integration struct {
		ID          string       `json:"id"`
		Name        string       `json:"name"`
		Connections []connection `json:"connections"`
	}
	byID := map[string]int{}
	var integrations []integration
	for _, entry := range entries {
		if registered != nil && !registered[entry.IntegrationID] {
			continue
		}
		idx, ok := byID[entry.IntegrationID]
		if !ok {
			idx = len(integrations)
			byID[entry.IntegrationID] = idx
			integrations = append(integrations, integration{ID: entry.IntegrationID, Name: entry.IntegrationID})
		}
		integrations[idx].Connections = append(integrations[idx].Connections, connection{
			Type: "credential", ID: entry.ID, Label: entry.Label, Method: entry.Value.Type, active: entry.Active,
		})
	}
	for i := range integrations {
		connections := integrations[i].Connections
		// v2.5 stores and exports inactive-before-active rows, then integration.list reverses
		// the complete per-integration order before appending environment connections.
		sort.SliceStable(connections, func(a, b int) bool {
			return !connections[a].active && connections[b].active
		})
		for left, right := 0, len(connections)-1; left < right; left, right = left+1, right-1 {
			connections[left], connections[right] = connections[right], connections[left]
		}
		integrations[i].Connections = connections
	}
	out, err := json.Marshal(integrations)
	if err != nil {
		t.Fatal(err)
	}
	return string(out) + "\n"
}

func TestOpenCodeAuthListFromImportMirrorsV25ReversedStoredOrder(t *testing.T) {
	stdin := []byte(`[
		{"id":"first-inactive","integrationID":"opencode","label":"first","active":false,"value":{"type":"key","key":"fake"}},
		{"id":"second-inactive","integrationID":"opencode","label":"second","active":false,"value":{"type":"key","key":"fake"}},
		{"id":"selected","integrationID":"opencode","label":"selected","active":true,"value":{"type":"oauth","refresh":"fake","access":"fake","expires":1}}
	]`)
	var list []struct {
		Connections []struct {
			ID string `json:"id"`
		} `json:"connections"`
	}
	if err := json.Unmarshal([]byte(openCodeAuthListFromImport(t, stdin, nil)), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || len(list[0].Connections) != 3 {
		t.Fatalf("fake auth list shape = %#v", list)
	}
	got := []string{list[0].Connections[0].ID, list[0].Connections[1].ID, list[0].Connections[2].ID}
	want := []string{"selected", "second-inactive", "first-inactive"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stored connection order = %#v, want reversed v2.5 order %#v", got, want)
	}
}

type openCodeRunnerState struct {
	calls                []openCodeRecordedCall
	versionOutput        string
	versionResult        *tools.CmdResult
	exportPayload        string
	exportLive           []byte
	exportResult         *tools.CmdResult
	importResult         *tools.CmdResult
	listPayload          string
	listDynamic          string
	listResult           *tools.CmdResult
	createDB             bool
	dbMode               os.FileMode
	imported             bool
	dbAtImport           bool
	dbModeAtImport       os.FileMode
	dbParentModeAtImport os.FileMode
	sourceDB             string
	registered           map[string]bool
	sourceListPayload    string
	sourceListResult     *tools.CmdResult
	sourceListLive       []byte
}

func newOpenCodeRunnerState() *openCodeRunnerState {
	return &openCodeRunnerState{
		versionOutput: "2.5.0\n",
		exportPayload: testOpenCodeExportPayload,
		createDB:      true,
		dbMode:        0o600,
	}
}

func (s *openCodeRunnerState) run(t *testing.T) openCodeProcessFunc {
	t.Helper()
	return func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
		if len(c.Argv) == 0 {
			t.Fatalf("empty process argv")
		}
		rec := openCodeRecordedCall{
			argv:      append([]string(nil), c.Argv...),
			env:       append([]string(nil), c.Env...),
			dir:       c.Dir,
			stdinLive: c.Stdin,
			maxOutput: c.MaxOutput,
			reapGroup: c.ReapGroup,
		}
		if c.Stdin != nil {
			rec.stdinCopy = append([]byte(nil), c.Stdin...)
		}
		s.calls = append(s.calls, rec)
		args := c.Argv[1:]
		switch {
		case len(args) == 1 && args[0] == "--version":
			if s.versionResult != nil {
				return *s.versionResult, nil
			}
			return tools.CmdResult{Stdout: []byte(s.versionOutput)}, nil
		case len(args) >= 2 && args[0] == "auth" && args[1] == "export":
			if s.exportResult != nil {
				return *s.exportResult, nil
			}
			out := []byte(s.exportPayload)
			s.exportLive = out
			return tools.CmdResult{Stdout: out}, nil
		case len(args) >= 2 && args[0] == "auth" && args[1] == "list":
			if s.sourceDB != "" && parseEnv(t, c.Env)["OPENCODE_DB"] == s.sourceDB {
				if s.sourceListResult != nil {
					return *s.sourceListResult, nil
				}
				out := []byte(s.sourceListPayload)
				s.sourceListLive = out
				return tools.CmdResult{Stdout: out}, nil
			}
			if s.listResult != nil {
				return *s.listResult, nil
			}
			if !s.imported {
				return tools.CmdResult{Stdout: []byte("[]\n")}, nil
			}
			payload := s.listPayload
			if payload == "" {
				payload = s.listDynamic
			}
			return tools.CmdResult{Stdout: []byte(payload)}, nil
		case len(args) >= 2 && args[0] == "auth" && args[1] == "import":
			if s.importResult != nil {
				return *s.importResult, nil
			}
			if len(c.Stdin) > openCodeAuthMaxBytes {
				t.Fatalf("test runner received oversized stdin: %d", len(c.Stdin))
			}
			s.listDynamic = openCodeAuthListFromImport(t, c.Stdin, s.registered)
			env := parseEnv(t, c.Env)
			db := env["OPENCODE_DB"]
			if db == "" {
				t.Fatalf("import environment has no OPENCODE_DB")
			}
			st, err := os.Lstat(db)
			if err != nil {
				t.Fatalf("private DB was not precreated before import: %v", err)
			}
			s.dbAtImport = true
			s.dbModeAtImport = st.Mode().Perm()
			parent, err := os.Lstat(filepath.Dir(db))
			if err != nil {
				t.Fatal(err)
			}
			s.dbParentModeAtImport = parent.Mode().Perm()
			if s.createDB {
				if err := os.WriteFile(db, []byte("private-login-db"), s.dbMode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(db, s.dbMode); err != nil {
					t.Fatal(err)
				}
				s.imported = true
			}
			return tools.CmdResult{}, nil
		default:
			t.Fatalf("unexpected fake opencode argv %q", strings.Join(c.Argv, " "))
			return tools.CmdResult{}, errors.New("unreachable")
		}
	}
}

func requireZeroed(t *testing.T, name string, b []byte) {
	t.Helper()
	if b == nil {
		return
	}
	if !bytes.Equal(b, make([]byte, len(b))) {
		t.Errorf("%s buffer was not zeroed", name)
	}
}

func openCodeSessionRoots(t *testing.T, base string) []string {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	var roots []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), openCodeSessionMemoryPrefix) {
			roots = append(roots, filepath.Join(base, entry.Name()))
		}
	}
	return roots
}

func requireNoOpenCodeSessionRoots(t *testing.T, base string) {
	t.Helper()
	if roots := openCodeSessionRoots(t, base); len(roots) != 0 {
		t.Errorf("private session roots left behind: %v", roots)
	}
}

type openCodeRuleProbe struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type openCodeAgentProbe struct {
	System      string              `json:"system"`
	Description string              `json:"description"`
	Mode        string              `json:"mode"`
	Hidden      bool                `json:"hidden"`
	Permissions []openCodeRuleProbe `json:"permissions"`
}

type openCodeMCPProbe struct {
	Type        string            `json:"type"`
	Command     []string          `json:"command"`
	Cwd         string            `json:"cwd"`
	Environment map[string]string `json:"environment"`
	CodeMode    bool              `json:"codemode"`
	Protocol    string            `json:"protocol"`
	Pool        bool              `json:"pool"`
	Timeout     map[string]int    `json:"timeout"`
}

type openCodeConfigProbe struct {
	Schema       string                        `json:"$schema"`
	Update       string                        `json:"update"`
	Share        string                        `json:"share"`
	Model        string                        `json:"model"`
	DefaultAgent string                        `json:"default_agent"`
	Permissions  []openCodeRuleProbe           `json:"permissions"`
	Policies     []openCodeRuleProbe           `json:"policies"`
	Agents       map[string]openCodeAgentProbe `json:"agents"`
	MCP          struct {
		Servers map[string]openCodeMCPProbe `json:"servers"`
	} `json:"mcp"`
	Experimental map[string]any `json:"experimental"`
}

func readOpenCodeSessionConfig(t *testing.T, root string) ([]byte, openCodeConfigProbe, map[string]json.RawMessage) {
	t.Helper()
	path := filepath.Join(root, "config", "opencode.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var typed openCodeConfigProbe
	if err := json.Unmarshal(raw, &typed); err != nil {
		t.Fatalf("session config is not JSON: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	return raw, typed, top
}

func readOpenCodeAuthPolicies(t *testing.T, path string) []openCodeRuleProbe {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Policies []openCodeRuleProbe `json:"policies"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("auth config %s is not JSON: %v", path, err)
	}
	return cfg.Policies
}

func TestPrepareOpenCodeLaunchSuccess(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	// If preparation ever queried the source login list on success, this valid proof payload
	// would add a fifth call and fail the call-count assertion below.
	state.sourceDB = f.sourceDB
	state.sourceListPayload = testOpenCodeSourceOtherUsable
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	root := filepath.Dir(spec.cwd)
	if !strings.HasPrefix(filepath.Base(root), openCodeSessionMemoryPrefix) {
		t.Errorf("private root %q does not use exact prefix %q", root, openCodeSessionMemoryPrefix)
	}
	if filepath.Dir(root) != f.memoryRoot {
		t.Errorf("private root is %q, want direct child of %q", root, f.memoryRoot)
	}
	if spec.exe != f.exePath {
		t.Errorf("exe = %q, want %q", spec.exe, f.exePath)
	}
	if !reflect.DeepEqual(spec.args, []string{"acp", "--log-level", "none"}) {
		t.Errorf("args = %#v, want acp --log-level none", spec.args)
	}
	if spec.effort != "high" {
		t.Errorf("effort = %q, want retained high for ACP validation", spec.effort)
	}
	if spec.cwd != filepath.Join(root, "cwd") {
		t.Errorf("cwd = %q, want private empty cwd", spec.cwd)
	}
	entries, err := os.ReadDir(spec.cwd)
	if err != nil || len(entries) != 0 {
		t.Errorf("private cwd entries = %v, err %v; want empty", entries, err)
	}

	if len(state.calls) != 4 {
		t.Fatalf("calls = %d, want version/export/import/list", len(state.calls))
	}
	// Exact v2.5 auth CLI evidence encoded in these argv:
	// - packages/cli/src/commands/commands.ts defines auth export's optional positional target
	//   (integration ID or name), auth import's optional file (stdin when omitted), auth list
	//   --format json, and global --standalone/--log-level flags.
	// - packages/cli/src/commands/handlers/auth/export.ts writes the credential array, including
	//   secrets, as JSON to stdout.
	// - handlers/auth/import.ts reads stdin when no file is supplied, decodes Schema.Array(
	//   CredentialLegacy.Entry), skips duplicate credential IDs, and writes only a count summary.
	// - handlers/auth/list.ts writes [{id,name,connections}] for integrations with connections;
	//   connections carry labels/methods, never credential values.
	for i, want := range [][]string{
		{f.exePath, "--version"},
		{f.exePath, "auth", "export", "anthropic", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "import", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"},
	} {
		if !reflect.DeepEqual(state.calls[i].argv, want) {
			t.Errorf("call %d argv = %#v, want %#v", i, state.calls[i].argv, want)
		}
		if state.calls[i].dir != spec.cwd {
			t.Errorf("call %d cwd = %q, want private cwd", i, state.calls[i].dir)
		}
		if state.calls[i].maxOutput != openCodeAuthMaxBytes || !state.calls[i].reapGroup {
			t.Errorf("call %d maxOutput/reapGroup = %d/%v", i, state.calls[i].maxOutput, state.calls[i].reapGroup)
		}
	}
	wantPrivateDB := filepath.Join(root, "data-home", "opencode", "opencode.db")
	versionEnv := parseEnv(t, state.calls[0].env)
	exportEnv := parseEnv(t, state.calls[1].env)
	importEnv := parseEnv(t, state.calls[2].env)
	listEnv := parseEnv(t, state.calls[3].env)
	if versionEnv["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("version OPENCODE_DB = %q, want private %q", versionEnv["OPENCODE_DB"], wantPrivateDB)
	}
	if exportEnv["OPENCODE_DB"] != f.sourceDB {
		t.Errorf("export OPENCODE_DB = %q, want source %q", exportEnv["OPENCODE_DB"], f.sourceDB)
	}
	if importEnv["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("import OPENCODE_DB = %q, want private %q", importEnv["OPENCODE_DB"], wantPrivateDB)
	}
	if listEnv["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("list OPENCODE_DB = %q, want private %q", listEnv["OPENCODE_DB"], wantPrivateDB)
	}
	readConfigPath := filepath.Join(root, "auth-read-config", "opencode.json")
	importConfigPath := filepath.Join(root, "auth-import-config", "opencode.json")
	for name, phaseEnv := range map[string]map[string]string{"version": versionEnv, "export": exportEnv, "list": listEnv} {
		if phaseEnv["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "auth-read-config") || phaseEnv["OPENCODE_CONFIG"] != readConfigPath {
			t.Errorf("%s uses config dir/file %q/%q, want read-only phase config", name, phaseEnv["OPENCODE_CONFIG_DIR"], phaseEnv["OPENCODE_CONFIG"])
		}
	}
	if importEnv["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "auth-import-config") || importEnv["OPENCODE_CONFIG"] != importConfigPath {
		t.Errorf("import uses config dir/file %q/%q, want import phase config", importEnv["OPENCODE_CONFIG_DIR"], importEnv["OPENCODE_CONFIG"])
	}
	if !state.dbAtImport || state.dbModeAtImport != 0o600 || state.dbParentModeAtImport != 0o700 {
		t.Errorf("private DB at import existed %v with file/parent modes %04o/%04o, want true 0600/0700", state.dbAtImport, state.dbModeAtImport, state.dbParentModeAtImport)
	}

	var imported []struct {
		ID            string          `json:"id"`
		IntegrationID string          `json:"integrationID"`
		Active        bool            `json:"active"`
		Value         json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(state.calls[2].stdinCopy, &imported); err != nil {
		t.Fatalf("import stdin is not credential JSON: %v", err)
	}
	if len(imported) != 2 || imported[0].ID != "cred_oauth" || imported[1].ID != "cred_plan" {
		t.Fatalf("import stdin credential IDs are not exactly the scoped stored accounts")
	}
	if !imported[0].Active || imported[1].Active {
		t.Errorf("import stdin active flags = %v/%v, want exported true/false preserved", imported[0].Active, imported[1].Active)
	}
	for _, entry := range imported {
		if entry.IntegrationID != "anthropic" {
			t.Errorf("import stdin contains unscoped integration %q", entry.IntegrationID)
		}
	}
	checkNoSecrets(t, "import stdin", string(state.calls[2].stdinCopy), testOpenCodeOtherKeySecret)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireZeroed(t, "auth import stdin", state.calls[2].stdinLive)

	sourceAfter, err := os.ReadFile(f.sourceDB)
	if err != nil {
		t.Fatal(err)
	}
	if string(sourceAfter) != "original-login-db-marker" {
		t.Errorf("source DB content changed")
	}

	env := parseEnv(t, spec.env)
	wantRoots := map[string]string{
		"HOME":            filepath.Join(root, "home"),
		"XDG_CONFIG_HOME": filepath.Join(root, "config-home"),
		"XDG_DATA_HOME":   filepath.Join(root, "data-home"),
		"XDG_CACHE_HOME":  filepath.Join(root, "cache-home"),
		"XDG_STATE_HOME":  filepath.Join(root, "state-home"),
		"XDG_RUNTIME_DIR": filepath.Join(root, "runtime"),
		"TMPDIR":          filepath.Join(root, "tmp"),
	}
	for key, want := range wantRoots {
		if env[key] != want {
			t.Errorf("session env %s = %q, want %q", key, env[key], want)
		}
	}
	if env["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "config") {
		t.Errorf("session OPENCODE_CONFIG_DIR = %q", env["OPENCODE_CONFIG_DIR"])
	}
	if env["OPENCODE_CONFIG"] != filepath.Join(root, "config", "opencode.json") {
		t.Errorf("session OPENCODE_CONFIG = %q", env["OPENCODE_CONFIG"])
	}
	if env["OPENCODE_DB"] != wantPrivateDB {
		t.Errorf("session OPENCODE_DB = %q, want %q", env["OPENCODE_DB"], wantPrivateDB)
	}
	for key, want := range map[string]string{
		"OPENCODE_DISABLE_PROJECT_CONFIG": "1",
		"OPENCODE_CONFIG_PROJECT_DISABLE": "1",
		"OPENCODE_DISABLE_CLAUDE_CODE":    "1",
		"OPENCODE_DISABLE_AUTOUPDATE":     "1",
		"OPENCODE_DISABLE_FILEWATCHER":    "1",
		"OPENCODE_FILEWATCHER_DISABLE":    "1",
		"OPENCODE_DISABLE_FFF":            "1",
		"NO_COLOR":                        "1",
	} {
		if env[key] != want {
			t.Errorf("session env %s = %q, want %q", key, env[key], want)
		}
	}
	for _, absent := range []string{
		"OPENCODE_CONFIG_CONTENT", "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY",
		"OPENAI_API_KEY", "AWS_ACCESS_KEY_ID", "UNKNOWN_TOKEN", "FAZAI_SOCKET", "FAZAI_MCP_SESSION",
	} {
		if _, ok := env[absent]; ok {
			t.Errorf("session env unexpectedly contains %s", absent)
		}
	}

	configRaw, cfg, top := readOpenCodeSessionConfig(t, root)
	for _, key := range []string{
		"$schema", "update", "share", "automations", "snapshots", "formatter", "lsp", "websearch", "warming",
		"compaction", "skills", "commands", "instructions", "plugins", "permissions", "policies", "default_agent", "agents", "mcp", "experimental",
	} {
		if _, ok := top[key]; !ok {
			t.Errorf("session config missing explicit key %q", key)
		}
	}
	if cfg.Schema != "https://opencode.ai/config.json" || cfg.Update != "disable" || cfg.Share != "disabled" {
		t.Errorf("schema/update/share = %q/%q/%q", cfg.Schema, cfg.Update, cfg.Share)
	}
	if cfg.Model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("model = %q, want base provider/model without unverified variant", cfg.Model)
	}
	if cfg.DefaultAgent != "fazai" {
		t.Errorf("default_agent = %q", cfg.DefaultAgent)
	}
	wantPermission := []openCodeRuleProbe{
		{Action: "*", Resource: "*", Effect: "deny"},
		{Action: "fazai_*", Resource: "*", Effect: "allow"},
	}
	if !reflect.DeepEqual(cfg.Permissions, wantPermission) {
		t.Errorf("permissions = %#v", cfg.Permissions)
	}
	wantPolicies := []openCodeRuleProbe{
		{Action: "tool.use", Resource: "*", Effect: "deny"},
		{Action: "tool.use", Resource: "fazai_*:*", Effect: "allow"},
		{Action: "plugin.use", Resource: "*", Effect: "deny"},
		{Action: "skill.use", Resource: "*", Effect: "deny"},
		{Action: "mcp.use", Resource: "*", Effect: "deny"},
		{Action: "mcp.use", Resource: "fazai", Effect: "allow"},
		{Action: "websearch.use", Resource: "*", Effect: "deny"},
		{Action: "integration.connect", Resource: "*", Effect: "deny"},
		{Action: "provider.use", Resource: "*", Effect: "deny"},
		{Action: "provider.use", Resource: "anthropic", Effect: "allow"},
		{Action: "integration.use", Resource: "*", Effect: "deny"},
		{Action: "integration.use", Resource: "anthropic", Effect: "allow"},
		{Action: "integration.use", Resource: "anthropic#*", Effect: "allow"},
	}
	if !reflect.DeepEqual(cfg.Policies, wantPolicies) {
		t.Errorf("policies = %#v", cfg.Policies)
	}
	fazaiAgent, ok := cfg.Agents["fazai"]
	if !ok {
		t.Fatalf("session config has no fazai agent")
	}
	if fazaiAgent.System != systemPromptWithSuffix("opencode test suffix") {
		t.Errorf("fazai system prompt does not use shared prompt and suffix")
	}
	if fazaiAgent.Mode != "primary" || fazaiAgent.Hidden {
		t.Errorf("fazai agent mode/hidden = %q/%v", fazaiAgent.Mode, fazaiAgent.Hidden)
	}
	if !reflect.DeepEqual(fazaiAgent.Permissions, wantPermission) {
		t.Errorf("fazai agent permissions = %#v", fazaiAgent.Permissions)
	}
	// v2.5's built-in visible primary agents are exactly build and plan: agent.ts makes build
	// primary, makes compaction/title/summary primary but hidden, and makes general/explore
	// subagents; plan.ts makes plan primary and does not hide it. External plugins are absent.
	for _, name := range []string{"build", "general", "explore", "plan"} {
		if agent, ok := cfg.Agents[name]; !ok || !agent.Hidden {
			t.Errorf("built-in agent %q hidden = %v, present %v", name, agent.Hidden, ok)
		}
	}
	if len(cfg.MCP.Servers) != 1 {
		t.Fatalf("mcp servers = %d, want exactly fazai", len(cfg.MCP.Servers))
	}
	server, ok := cfg.MCP.Servers["fazai"]
	if !ok {
		t.Fatalf("fazai MCP server missing")
	}
	if server.Type != "local" || server.Protocol != "legacy" || server.CodeMode || server.Pool {
		t.Errorf("MCP type/protocol/codemode/pool = %q/%q/%v/%v", server.Type, server.Protocol, server.CodeMode, server.Pool)
	}
	if !reflect.DeepEqual(server.Command, []string{f.mcpPath, "mcp"}) {
		t.Errorf("MCP command = %#v", server.Command)
	}
	if server.Cwd != spec.cwd {
		t.Errorf("MCP cwd = %q, want %q", server.Cwd, spec.cwd)
	}
	wantMCPEnv := map[string]string{"FAZAI_SOCKET": testOpenCodeSocket, "FAZAI_MCP_SESSION": testOpenCodeCapability}
	if !reflect.DeepEqual(server.Environment, wantMCPEnv) {
		t.Errorf("MCP environment = %#v", server.Environment)
	}
	wantTimeout := map[string]int{"startup": openCodeMCPStartupMS, "catalog": openCodeMCPCatalogMS, "execution": openCodeMCPExecutionMS}
	if !reflect.DeepEqual(server.Timeout, wantTimeout) {
		t.Errorf("MCP timeout = %#v", server.Timeout)
	}
	// Media flag evidence: v2.5 packages/core/src/session/blob.ts uses media_blob only to move
	// inline user/tool data: media into the SQLite blob table and explicitly keeps media inline when
	// the flag is off; packages/core/src/tool/mcp.ts converts accepted MCP image parts directly to
	// data: file content independent of that flag; packages/tui/src/config/flag.ts uses rich_media
	// only for TUI display/attachments. Neither flag gates ACP MCP screenshot image content.
	for _, flag := range []string{
		"all_flags", "todo", "media_blob", "artifacts", "console_watches", "full_codemode", "codemode_repl",
		"codemode_agents", "machines", "machine_relays", "home_memory", "project_overlay", "opencode_api", "mcp_skills",
		"compaction_jobs", "sqlite_fts", "google_ai_plan", "browser_stream_tunnel", "rich_media", "mcp_apps", "video_generate", "image_generate",
	} {
		if value, ok := cfg.Experimental[flag]; !ok || value != false {
			t.Errorf("experimental.%s = %#v, present %v; want false", flag, value, ok)
		}
	}

	// Phase-policy evidence: v2.5 server/src/handlers/integration.ts:26-31,63-67 filters
	// integration.connect-denied integrations out of integration.list; server/src/handlers/
	// credential.ts:30-36 nevertheless requires integration.connect for every credential.create,
	// using exactly the payload integrationID as the resource. Hence reads omit the statement,
	// import gets literal scoped exceptions, and the ACP session keeps the blanket deny.
	readPolicies := readOpenCodeAuthPolicies(t, readConfigPath)
	wantReadPolicies := []openCodeRuleProbe{
		{Action: "tool.use", Resource: "*", Effect: "deny"},
		{Action: "plugin.use", Resource: "*", Effect: "deny"},
		{Action: "skill.use", Resource: "*", Effect: "deny"},
		{Action: "mcp.use", Resource: "*", Effect: "deny"},
		{Action: "websearch.use", Resource: "*", Effect: "deny"},
	}
	if !reflect.DeepEqual(readPolicies, wantReadPolicies) {
		t.Errorf("read-only auth policies = %#v, want shared metadata policy with no integration.connect statement", readPolicies)
	}
	readRaw, err := os.ReadFile(readConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(readRaw) != openCodeCatalogConfig {
		t.Errorf("read-only auth config does not reuse shared openCodeCatalogConfig")
	}
	importPolicies := readOpenCodeAuthPolicies(t, importConfigPath)
	wantImportPolicies := append(append([]openCodeRuleProbe{}, wantReadPolicies...),
		openCodeRuleProbe{Action: "integration.connect", Resource: "*", Effect: "deny"},
		openCodeRuleProbe{Action: "integration.connect", Resource: "anthropic", Effect: "allow"},
	)
	if !reflect.DeepEqual(importPolicies, wantImportPolicies) {
		t.Errorf("import auth policies = %#v, want scoped literal connect exception", importPolicies)
	}
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "anthropic"); got != "allow" {
		t.Errorf("selected integration connect effect = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "openai"); got != "deny" {
		t.Errorf("unselected integration connect effect = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.connect", "anthropic"); got != "deny" {
		t.Errorf("ACP selected integration connect effect = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.connect", "openai"); got != "deny" {
		t.Errorf("ACP unselected integration connect effect = %q, want deny", got)
	}
	for path, mode := range map[string]os.FileMode{
		filepath.Join(root, "config", "opencode.json"): 0o600,
		readConfigPath:   0o600,
		importConfigPath: 0o600,
		wantPrivateDB:    0o600,
	} {
		st, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Mode().IsRegular() || st.Mode().Perm() != mode {
			t.Errorf("%s mode = %v", path, st.Mode())
		}
	}

	combined := string(configRaw) + strings.Join(spec.args, "\x00") + strings.Join(spec.env, "\x00")
	checkNoSecrets(t, "session config/argv/env", combined, testOpenCodeAuthSecrets...)
	checkNoSecrets(t, "session config/argv/env", combined, testOpenCodeHostileConfig, testOpenCodeHostilePlugin, testOpenCodeHostileSkill)
	if strings.Contains(strings.Join(spec.args, "\x00")+strings.Join(spec.env, "\x00"), testOpenCodeCapability) {
		t.Errorf("session capability appears in ACP argv/env instead of only the MCP server environment")
	}

	if err := spec.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("private root still exists after cleanup: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
}

func openCodeWildcardForTest(input, pattern string) bool {
	// This mirrors the used subset of v2.5 core/src/util/wildcard.ts: * means .* and ? means
	// any byte, regex punctuation is literal, backslashes normalize to slashes, and dot matches
	// newlines. Linux policy evaluation is case-sensitive, so no case folding is applied here.
	var expr strings.Builder
	expr.WriteString("(?s)^")
	for _, r := range strings.ReplaceAll(pattern, `\`, "/") {
		switch r {
		case '*':
			expr.WriteString(".*")
		case '?':
			expr.WriteString(".")
		default:
			expr.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	expr.WriteString("$")
	return regexp.MustCompile(expr.String()).MatchString(strings.ReplaceAll(input, `\`, "/"))
}

func openCodePermissionForTest(rules []openCodeRuleProbe, action, resource string) string {
	// v2.5 core/src/permission/policy.ts uses ordered last-match-wins rules and defaults to ask.
	effect := "ask"
	for _, rule := range rules {
		if openCodeWildcardForTest(action, rule.Action) && openCodeWildcardForTest(resource, rule.Resource) {
			effect = rule.Effect
		}
	}
	return effect
}

func openCodeManagedPolicyForTest(policies []openCodeRuleProbe, action, resource string) string {
	// v2.5 core/src/managed-policy.ts uses findLast over the ordered statements and defaults to allow.
	effect := "allow"
	for _, policy := range policies {
		if policy.Action == action && openCodeWildcardForTest(resource, policy.Resource) {
			effect = policy.Effect
		}
	}
	return effect
}

func TestOpenCodeSessionConfigAuthorizationMatrix(t *testing.T) {
	// Exact upstream evidence encoded here:
	// - v2.5 packages/schema/src/permission.ts: Rule is {action, resource, effect}, Ruleset is an array.
	// - v2.5 packages/core/src/permission/policy.ts: matchLast uses rules.findLast and evaluate defaults to ask.
	// - v2.5 packages/core/src/tool/mcp.ts: an MCP tool asserts its effective tool action with resources ["*"].
	// - v2.5 packages/core/src/tool/runtime.ts: namespaced effective names are <namespace>_<normalized-tool>.
	// - v2.5 packages/core/src/managed-policy.ts: toolPolicy matches action "tool.use" against
	//   `${request.action}:${resource}`; the approved exception is exactly fazai_*:*, not a broader bare prefix.
	// - v2.5 and v2.2.6 packages/schema/src/config/policy.ts: provider.use is a provider ID;
	//   integration.use is <integration>#<account>, or the bare integration for connectionless use.
	// - v2.5 packages/core/src/config/plugin/policy.ts removes an MCP server when mcp.use denies its exact name.
	raw, err := openCodeSessionConfig("/bin/fazai", "/private/cwd", "/run/fazai.sock", "capability", "anthropic", "anthropic", "anthropic/claude", "prompt")
	if err != nil {
		t.Fatal(err)
	}
	var cfg openCodeConfigProbe
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}

	permissionCases := []struct {
		name     string
		action   string
		resource string
		want     string
	}{
		{name: "fazai MCP screenshot allowed", action: "fazai_screenshot", resource: "*", want: "allow"},
		{name: "fazai MCP click allowed", action: "fazai_click", resource: "*", want: "allow"},
		{name: "shell denied", action: "shell", resource: "*", want: "deny"},
		{name: "read denied", action: "read", resource: "/tmp/example", want: "deny"},
		{name: "write denied", action: "write", resource: "/tmp/example", want: "deny"},
		{name: "artifact denied", action: "artifact_create", resource: "*", want: "deny"},
		{name: "question denied", action: "question", resource: "*", want: "deny"},
		{name: "other MCP namespace denied", action: "evil_screenshot", resource: "*", want: "deny"},
		{name: "similar MCP namespace denied", action: "fazai2_screenshot", resource: "*", want: "deny"},
	}
	for _, tc := range permissionCases {
		t.Run("permission/"+tc.name, func(t *testing.T) {
			if got := openCodePermissionForTest(cfg.Permissions, tc.action, tc.resource); got != tc.want {
				t.Errorf("permission effect = %q, want %q", got, tc.want)
			}
			agent := cfg.Agents["fazai"]
			if got := openCodePermissionForTest(agent.Permissions, tc.action, tc.resource); got != tc.want {
				t.Errorf("agent permission effect = %q, want %q", got, tc.want)
			}
		})
	}

	toolCases := []struct {
		name     string
		action   string
		resource string
		want     string
	}{
		{name: "fazai screenshot policy allowed", action: "fazai_screenshot", resource: "*", want: "allow"},
		{name: "fazai input policy allowed", action: "fazai_input", resource: "*", want: "allow"},
		{name: "shell policy denied", action: "shell", resource: "git *", want: "deny"},
		{name: "read policy denied", action: "read", resource: "/tmp/example", want: "deny"},
		{name: "artifact policy denied", action: "artifact_create", resource: "*", want: "deny"},
		{name: "other MCP namespace policy denied", action: "evil_screenshot", resource: "*", want: "deny"},
		{name: "similar MCP namespace policy denied", action: "fazai2_screenshot", resource: "*", want: "deny"},
	}
	for _, tc := range toolCases {
		t.Run("tool policy/"+tc.name, func(t *testing.T) {
			resource := tc.action + ":" + tc.resource
			if got := openCodeManagedPolicyForTest(cfg.Policies, "tool.use", resource); got != tc.want {
				t.Errorf("tool.use effect for %q = %q, want %q", resource, got, tc.want)
			}
		})
	}

	simplePolicyCases := []struct {
		name     string
		action   string
		resource string
		want     string
	}{
		{name: "fazai MCP server allowed", action: "mcp.use", resource: "fazai", want: "allow"},
		{name: "other MCP server denied", action: "mcp.use", resource: "evil", want: "deny"},
		{name: "similar MCP server denied", action: "mcp.use", resource: "fazai2", want: "deny"},
		{name: "selected provider allowed", action: "provider.use", resource: "anthropic", want: "allow"},
		{name: "other provider denied", action: "provider.use", resource: "openai", want: "deny"},
		{name: "selected bare integration allowed", action: "integration.use", resource: "anthropic", want: "allow"},
		{name: "selected account integration allowed", action: "integration.use", resource: "anthropic#org_123", want: "allow"},
		{name: "similar integration denied", action: "integration.use", resource: "anthropic-evil", want: "deny"},
		{name: "other account integration denied", action: "integration.use", resource: "openai#acct", want: "deny"},
		{name: "new integration connection denied", action: "integration.connect", resource: "anthropic", want: "deny"},
		{name: "plugins denied", action: "plugin.use", resource: "anything", want: "deny"},
		{name: "skills denied", action: "skill.use", resource: "anything", want: "deny"},
		{name: "websearch denied", action: "websearch.use", resource: "opencode", want: "deny"},
	}
	for _, tc := range simplePolicyCases {
		t.Run("managed policy/"+tc.name, func(t *testing.T) {
			if got := openCodeManagedPolicyForTest(cfg.Policies, tc.action, tc.resource); got != tc.want {
				t.Errorf("%s %q effect = %q, want %q", tc.action, tc.resource, got, tc.want)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchEmptyModelSelectsCatalogDefault(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	opts := f.options()
	opts.Model = ""
	catalog := openCodeTestCatalog(t, "anthropic/claude-sonnet-4-5")
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch with empty model and frozen effort: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("spec model = %q, want selected catalog default", spec.model)
	}
	if spec.effort != "high" {
		t.Errorf("effort = %q, want high retained for ACP validation", spec.effort)
	}
	if len(state.calls) != 4 {
		t.Fatalf("calls = %d, want version/export/import/private list", len(state.calls))
	}
	wantExport := []string{f.exePath, "auth", "export", "anthropic", "--standalone", "--log-level", "none"}
	if !reflect.DeepEqual(state.calls[1].argv, wantExport) {
		t.Errorf("export argv = %#v, want scoped selected provider %#v", state.calls[1].argv, wantExport)
	}
	var imported []struct {
		ID            string `json:"id"`
		IntegrationID string `json:"integrationID"`
	}
	if err := json.Unmarshal(state.calls[2].stdinCopy, &imported); err != nil {
		t.Fatal(err)
	}
	if len(imported) != 2 || imported[0].ID != "cred_oauth" || imported[1].ID != "cred_plan" {
		t.Fatalf("default-selected import credentials = %#v, want only scoped anthropic key/oauth credentials", imported)
	}
	for _, entry := range imported {
		if entry.IntegrationID != "anthropic" {
			t.Errorf("default-selected import contains unscoped integration %q", entry.IntegrationID)
		}
	}
	_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
	if cfg.Model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("config model = %q, want selected catalog default", cfg.Model)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "anthropic"); got != "allow" {
		t.Errorf("selected provider.use = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "openai"); got != "deny" {
		t.Errorf("unselected provider.use = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", "anthropic"); got != "allow" {
		t.Errorf("selected integration.use = %q, want allow", got)
	}
	root := filepath.Dir(spec.cwd)
	importPolicies := readOpenCodeAuthPolicies(t, filepath.Join(root, "auth-import-config", "opencode.json"))
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "anthropic"); got != "allow" {
		t.Errorf("anthropic import connect = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(importPolicies, "integration.connect", "openai"); got != "deny" {
		t.Errorf("unselected import connect = %q, want deny", got)
	}
	allows := 0
	for _, policy := range importPolicies {
		if policy.Action == "integration.connect" && policy.Effect == "allow" {
			allows++
			if policy.Resource != "anthropic" {
				t.Errorf("unexpected import connect allow resource %q", policy.Resource)
			}
		}
	}
	if allows != 1 {
		t.Errorf("import connect allows = %d, want exactly the selected provider integration", allows)
	}
}

func TestSelectOpenCodeLaunchModelExplicitVariantAndCatalogMembership(t *testing.T) {
	catalog := []core.ModelInfo{{ID: "anthropic/claude-sonnet-4-5", Name: "Sonnet"}}
	selection, err := selectOpenCodeLaunchModel("anthropic/claude-sonnet-4-5#fast", "", catalog)
	if err != nil {
		t.Fatalf("explicit catalog base with variant rejected: %v", err)
	}
	if selection.full != "anthropic/claude-sonnet-4-5#fast" || selection.provider != "anthropic" || selection.base != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("selection = %+v, want exact full variant plus provider/base", selection)
	}

	selection, err = selectOpenCodeLaunchModel("anthropic/claude-sonnet-4-5", "", catalog)
	if err != nil || selection.full != "anthropic/claude-sonnet-4-5" {
		t.Fatalf("explicit exact catalog selection = %+v, %v", selection, err)
	}

	_, err = selectOpenCodeLaunchModel("openai/gpt-5#fast", "", catalog)
	if err == nil {
		t.Fatal("absent explicit model accepted")
	}
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("absent explicit model err = %v, want ErrModelUnavailable", err)
	}
	var unavailable *ModelUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("absent explicit model err = %v, want *ModelUnavailableError", err)
	}
	if unavailable.Model != "openai/gpt-5#fast" {
		t.Errorf("ModelUnavailableError.Model = %q, want original full reference", unavailable.Model)
	}
	if !strings.Contains(err.Error(), "is not in the image-capable catalog") {
		t.Errorf("absent catalog diagnostic = %q, want image-capable catalog wording", err)
	}
	if strings.Contains(strings.ToLower(err.Error()), "entitlement") || strings.Contains(err.Error(), "no stored OpenCode login") {
		t.Errorf("catalog absence diagnostic is ambiguous with provider entitlement: %q", err)
	}
}

func TestSelectOpenCodeLaunchModelFallbackContract(t *testing.T) {
	catalog := []core.ModelInfo{
		{ID: "one/shared", Name: "shared"},
		{ID: "two/other", Name: "other"},
	}
	for _, tc := range []struct {
		name     string
		fallback string
		want     string
	}{
		{name: "no rejected model chooses first", fallback: "", want: "one/shared"},
		{name: "rejected base excludes every variant", fallback: "one/shared#fast", want: "two/other"},
		{name: "rejected bare base excludes itself", fallback: "one/shared", want: "two/other"},
		{name: "different rejected base keeps first candidate", fallback: "two/other#fast", want: "one/shared"},
		{name: "unknown valid rejected base excludes nothing", fallback: "one/unknown", want: "one/shared"},
		{name: "malformed shape excludes nothing", fallback: "one", want: "one/shared"},
		{name: "malformed variant excludes nothing", fallback: "one/shared#x#y", want: "one/shared"},
		{name: "unsafe provider shape excludes nothing", fallback: "evil*/shared", want: "one/shared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selection, err := selectOpenCodeLaunchModel("", tc.fallback, catalog)
			if err != nil {
				t.Fatalf("fallback selection: %v", err)
			}
			if selection.full != tc.want {
				t.Errorf("fallback selection = %q, want %q", selection.full, tc.want)
			}
		})
	}

	_, err := selectOpenCodeLaunchModel("", "one/shared#fast", catalog[:1])
	if err == nil || err.Error() != openCodeNoVisionModelMessage {
		t.Fatalf("all-excluded err = %v, want exact %q", err, openCodeNoVisionModelMessage)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Errorf("all-excluded ordinary error %v must not match ErrModelUnavailable", err)
	}
	_, err = selectOpenCodeLaunchModel("", "", nil)
	if err == nil || err.Error() != openCodeNoVisionModelMessage {
		t.Fatalf("empty catalog err = %v, want exact %q", err, openCodeNoVisionModelMessage)
	}
	_, err = selectOpenCodeLaunchModel("one/shared", "one/shared", catalog)
	if err == nil || !strings.Contains(err.Error(), "requires an empty model selection") {
		t.Fatalf("model/fallback conflict err = %v, want conflict rejection", err)
	}
}

func TestPrepareOpenCodeLaunchExplicitVariantKeepsFullSpecModel(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	opts := f.options()
	opts.Model = "anthropic/claude-sonnet-4-5#fast"
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch explicit variant: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != "anthropic/claude-sonnet-4-5#fast" {
		t.Errorf("spec model = %q, want exact full requested variant", spec.model)
	}
	_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
	if cfg.Model != "anthropic/claude-sonnet-4-5" {
		t.Errorf("config model = %q, want verified catalog base without unverified variant", cfg.Model)
	}
}

func TestPrepareOpenCodeLaunchFallbackSelectsDifferentVisionBase(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	opts := f.options()
	opts.Model = ""
	opts.OpenCodeFallbackFrom = "anthropic/claude-sonnet-4-5#fast"
	catalog := openCodeTestCatalog(t, "anthropic/claude-sonnet-4-5", "openai/gpt-5")
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch fallback: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != "openai/gpt-5" {
		t.Errorf("fallback spec model = %q, want first different vision base", spec.model)
	}
	wantExport := []string{f.exePath, "auth", "export", "openai", "--standalone", "--log-level", "none"}
	gotExport := []string{"<missing>"}
	if len(state.calls) >= 2 {
		gotExport = state.calls[1].argv
	}
	if !reflect.DeepEqual(gotExport, wantExport) {
		t.Fatalf("fallback export argv = %#v, want scoped alternative provider %#v", gotExport, wantExport)
	}
}

func TestPrepareOpenCodeLaunchCatalogSelectionFailuresBeforeAnyEffect(t *testing.T) {
	staticCatalog := func(ids ...string) openCodeCatalogResolver {
		return func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) {
			models := make([]core.ModelInfo, 0, len(ids))
			for _, id := range ids {
				models = append(models, core.ModelInfo{ID: id, Name: id})
			}
			return models, nil
		}
	}
	genericCause := errors.New("catalog backend unavailable")
	groupCause := errors.Join(errors.New("catalog process failed"), &tools.GroupKillError{Err: errors.New("kill failed")})
	for _, tc := range []struct {
		name        string
		model       string
		fallback    string
		catalog     openCodeCatalogResolver
		want        string
		exact       bool
		typedModel  bool
		typedCheck  func(error) bool
		ordinaryErr bool
	}{
		{
			name:       "explicit model absent from image catalog",
			model:      "openai/gpt-5#fast",
			catalog:    staticCatalog("anthropic/claude-sonnet-4-5"),
			want:       "is not in the image-capable catalog",
			typedModel: true,
		},
		{
			name:        "empty positive vision catalog",
			catalog:     staticCatalog(),
			want:        openCodeNoVisionModelMessage,
			exact:       true,
			ordinaryErr: true,
		},
		{
			name:        "fallback excludes every positive vision base",
			fallback:    "anthropic/claude-sonnet-4-5#fast",
			catalog:     staticCatalog("anthropic/claude-sonnet-4-5"),
			want:        openCodeNoVisionModelMessage,
			exact:       true,
			ordinaryErr: true,
		},
		{
			name:    "generic catalog failure preserves identity",
			catalog: func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) { return nil, genericCause },
			want:    genericCause.Error(),
			typedCheck: func(err error) bool {
				return err == genericCause
			},
			ordinaryErr: true,
		},
		{
			name: "catalog cancellation preserves typed identity",
			catalog: func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) {
				return nil, errors.Join(context.Canceled, errors.New("catalog canceled"))
			},
			want: "catalog canceled",
			typedCheck: func(err error) bool {
				return errors.Is(err, context.Canceled)
			},
			ordinaryErr: true,
		},
		{
			name:    "catalog group kill preserves typed identity",
			catalog: func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) { return nil, groupCause },
			want:    "catalog process failed",
			typedCheck: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
			ordinaryErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			opts := f.options()
			opts.Model = tc.model
			opts.OpenCodeFallbackFrom = tc.fallback
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), tc.catalog)
			if err == nil {
				t.Fatal("prepare succeeded, want catalog selection failure")
			}
			if tc.exact && err.Error() != tc.want {
				t.Errorf("err = %q, want exact %q", err, tc.want)
			}
			if !tc.exact && !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %q, want %q", err, tc.want)
			}
			if tc.typedModel && !errors.Is(err, ErrModelUnavailable) {
				t.Errorf("err = %v, want ErrModelUnavailable", err)
			}
			if tc.ordinaryErr && errors.Is(err, ErrModelUnavailable) && !tc.typedModel {
				t.Errorf("ordinary catalog failure %v must not match ErrModelUnavailable", err)
			}
			if tc.typedCheck != nil && !tc.typedCheck(err) {
				t.Errorf("err = %v, want original catalog error identity", err)
			}
			if len(state.calls) != 0 {
				t.Errorf("process calls = %d, want zero before catalog selection succeeds", len(state.calls))
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("catalog failure changed source DB: %q, %v", sourceAfter, readErr)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchCatalogLateCancelBeforeAnyEffect(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	ctx, cancel := context.WithCancel(context.Background())
	catalog := func(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
		cancel()
		return []core.ModelInfo{{ID: "anthropic/claude-sonnet-4-5", Name: "Sonnet"}}, nil
	}
	_, err := prepareOpenCodeLaunchWithCatalog(ctx, f.options(), state.run(t), catalog)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context cancellation after catalog response", err)
	}
	if len(state.calls) != 0 {
		t.Errorf("process calls = %d, want zero after late cancellation", len(state.calls))
	}
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchCatalogReceivesResolvedExecutableAndExactEnv(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{name: "copied custom env", env: []string{"PATH=/custom-bin", "XDG_RUNTIME_DIR=/ignored"}},
		{name: "explicit empty env", env: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			stop := errors.New("stop after catalog dependency capture")
			var gotExe string
			var gotEnv []string
			gotKind := core.AgentKind("")
			catalog := func(ctx context.Context, kind core.AgentKind, deps catalogDeps) ([]core.ModelInfo, error) {
				gotExe = deps.opencodeExe
				gotEnv = deps.env
				gotKind = kind
				return nil, stop
			}
			opts := f.options()
			opts.Env = tc.env
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
			if err != stop {
				t.Fatalf("err = %v, want sentinel catalog stop", err)
			}
			if gotKind != core.AgentOpenCode {
				t.Errorf("catalog kind = %q, want %q", gotKind, core.AgentOpenCode)
			}
			if gotExe != f.exePath {
				t.Errorf("catalog executable = %q, want exactly resolved %q", gotExe, f.exePath)
			}
			if gotEnv == nil {
				t.Fatal("catalog env is nil, losing an explicit empty environment")
			}
			if !reflect.DeepEqual(gotEnv, tc.env) {
				t.Errorf("catalog env = %#v, want exact base environment %#v", gotEnv, tc.env)
			}
			if len(state.calls) != 0 {
				t.Errorf("process calls = %d, want zero for sentinel catalog failure", len(state.calls))
			}
		})
	}
}

func testOpenCodeModellessState(t *testing.T, f *openCodeTestFixture) *openCodeRunnerState {
	t.Helper()
	state := newOpenCodeRunnerState()
	state.exportPayload = testOpenCodeModellessExportPayload
	state.sourceDB = f.sourceDB
	state.registered = testOpenCodeModellessRegisteredIntegrations()
	state.sourceListPayload = testOpenCodeModellessSourceList
	return state
}

func testOpenCodeExportWithout(t *testing.T, payload, id string) string {
	t.Helper()
	var entries []map[string]any
	if err := json.Unmarshal([]byte(payload), &entries); err != nil {
		t.Fatal(err)
	}
	kept := entries[:0]
	for _, entry := range entries {
		if entry["id"] != id {
			kept = append(kept, entry)
		}
	}
	out, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func testOpenCodeExportWithDuplicate(t *testing.T, payload, id string) string {
	t.Helper()
	var entries []map[string]any
	if err := json.Unmarshal([]byte(payload), &entries); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry["id"] == id {
			entries = append(entries, entry)
			break
		}
	}
	out, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPrepareOpenCodeLaunchDefaultMuseRealV25AuthShape(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := testOpenCodeModellessState(t, f)
	opts := f.options()
	opts.Model = ""
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch default Muse real v2.5 auth shape: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if spec.model != openCodeProvenVisionModel {
		t.Errorf("spec model = %q, want proven Muse default %q", spec.model, openCodeProvenVisionModel)
	}

	if len(state.calls) != 5 {
		t.Fatalf("calls = %d, want version/source list/export/import/private list", len(state.calls))
	}
	for i, want := range [][]string{
		{f.exePath, "--version"},
		{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "export", "opencode", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "import", "--standalone", "--log-level", "none"},
		{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"},
	} {
		if !reflect.DeepEqual(state.calls[i].argv, want) {
			t.Errorf("call %d argv = %#v, want %#v", i, state.calls[i].argv, want)
		}
	}
	if parseEnv(t, state.calls[1].env)["OPENCODE_DB"] != f.sourceDB {
		t.Errorf("source visibility list did not use the source DB")
	}

	var imported []struct {
		ID            string `json:"id"`
		IntegrationID string `json:"integrationID"`
		Active        bool   `json:"active"`
	}
	if err := json.Unmarshal(state.calls[3].stdinCopy, &imported); err != nil {
		t.Fatalf("import stdin is not credential JSON: %v", err)
	}
	wantIDs := []string{"cred_opencode_suprema", "cred_opencode_default"}
	if len(imported) != len(wantIDs) {
		t.Fatalf("imported credential count = %d, want scoped Console stored count %d", len(imported), len(wantIDs))
	}
	wantActive := map[string]bool{
		"cred_opencode_suprema": false,
		"cred_opencode_default": true,
	}
	for i, entry := range imported {
		if entry.ID != wantIDs[i] {
			t.Errorf("imported credential %d = %q, want %q", i, entry.ID, wantIDs[i])
		}
		if entry.Active != wantActive[entry.ID] {
			t.Errorf("imported credential %q active = %v, want exported selection preserved", entry.ID, entry.Active)
		}
		if entry.IntegrationID != "opencode" {
			t.Errorf("imported credential %q integration = %q, want scoped Console integration", entry.ID, entry.IntegrationID)
		}
	}
	checkNoSecrets(t, "default Muse import stdin", string(state.calls[3].stdinCopy), testOpenCodeStaleKeySecret)
	requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireZeroed(t, "auth import stdin", state.calls[3].stdinLive)

	importPolicies := readOpenCodeAuthPolicies(t, filepath.Join(filepath.Dir(spec.cwd), "auth-import-config", "opencode.json"))
	allowed := map[string]bool{}
	for _, policy := range importPolicies {
		if policy.Action == "integration.connect" && policy.Effect == "allow" {
			allowed[policy.Resource] = true
		}
	}
	if !allowed["opencode"] {
		t.Errorf("selected Console integration has no exact import connect allow")
	}
	if len(allowed) != 1 {
		t.Errorf("import connect allow identities = %#v, want exactly the scoped Console integration", allowed)
	}
	if allowed["retired-provider"] {
		t.Errorf("unregistered stale integration received an import connect allow")
	}

	_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
	if cfg.Model != openCodeProvenVisionModel {
		t.Errorf("config model = %q, want proven Muse default %q", cfg.Model, openCodeProvenVisionModel)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode-go"); got != "allow" {
		t.Errorf("selected provider.use = %q, want allow", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode"); got != "deny" {
		t.Errorf("credential integration as provider.use = %q, want deny", got)
	}
	if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", "opencode"); got != "allow" {
		t.Errorf("resolved integration.use = %q, want allow", got)
	}

	var privateList []struct {
		ID          string `json:"id"`
		Connections []struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		} `json:"connections"`
	}
	if err := json.Unmarshal([]byte(state.listDynamic), &privateList); err != nil {
		t.Fatalf("fake private auth list is malformed: %v", err)
	}
	for _, integration := range privateList {
		if integration.ID == "opencode" {
			if len(integration.Connections) != 2 || integration.Connections[0].ID != "cred_opencode_default" || integration.Connections[1].ID != "cred_opencode_suprema" {
				t.Errorf("opencode private connection order = %#v, want active Default then Suprema", integration.Connections)
			}
		}
		if integration.ID == "opencode-go" || integration.ID == "kimi-code-plan-global" || integration.ID == "kimi-code-plan-cn" {
			t.Errorf("env-only integration %q appeared in the stored-only private auth list", integration.ID)
		}
		if integration.ID == "openai" || integration.ID == "zai-coding-plan" || integration.ID == "retired-provider" {
			t.Errorf("unscoped integration %q appeared in the scoped private auth list", integration.ID)
		}
		for _, connection := range integration.Connections {
			if connection.Type == "env" {
				t.Errorf("environment connection reached the stored-only private auth list")
			}
		}
	}
}

func TestPrepareOpenCodeLaunchOpenCodeGoScopesCredentialIntegration(t *testing.T) {
	consoleSource := `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"env","name":"OPENCODE_API_KEY"}]},
		{"id":"opencode","name":"OpenCode","connections":[{"type":"credential","id":"cred_opencode_console","label":"Console","method":"oauth"}]},
		{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
	]`
	consoleCredential := `{"id":"cred_opencode_console","integrationID":"opencode","label":"Console","active":true,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800}}`
	otherCredential := `{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}`
	directCredential := `{"id":"cred_go_direct","integrationID":"opencode-go","label":"Direct","active":true,"value":{"type":"key","key":"` + testOpenCodeGoKeySecret + `"}}`
	inactiveConsoleCredential := `{"id":"cred_console_inactive","integrationID":"opencode","label":"Inactive Console","active":false,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800}}`
	directSource := `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"credential","id":"cred_go_direct","label":"Direct","method":"key"}]},
		{"id":"opencode","name":"OpenCode","connections":[
			{"type":"credential","id":"cred_console_external","label":"external","method":"external"},
			{"type":"credential","id":"cred_console_inactive","label":"Inactive Console","method":"oauth"}
		]}
	]`
	bothSource := `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"credential","id":"cred_go_direct","label":"Direct","method":"key"}]},
		{"id":"opencode","name":"OpenCode","connections":[{"type":"credential","id":"cred_opencode_console","label":"Console","method":"oauth"}]}
	]`

	cases := []struct {
		name              string
		sourceList        string
		exportPayload     string
		wantIntegration   string
		wantImportedIDs   []string
		wantAbsentSecrets []string
	}{
		{
			name:              "active Console oauth selects opencode integration",
			sourceList:        consoleSource,
			exportPayload:     `[` + consoleCredential + `,` + otherCredential + `]`,
			wantIntegration:   "opencode",
			wantImportedIDs:   []string{"cred_opencode_console"},
			wantAbsentSecrets: []string{testOpenCodeOtherKeySecret},
		},
		{
			name:              "direct Go key is preserved without active usable Console account",
			sourceList:        directSource,
			exportPayload:     `[` + directCredential + `,` + inactiveConsoleCredential + `]`,
			wantIntegration:   "opencode-go",
			wantImportedIDs:   []string{"cred_go_direct"},
			wantAbsentSecrets: []string{testOpenCodeRefreshSecret, testOpenCodeAccessSecret},
		},
		{
			name:              "active Console account wins over direct Go key",
			sourceList:        bothSource,
			exportPayload:     `[` + directCredential + `,` + consoleCredential + `]`,
			wantIntegration:   "opencode",
			wantImportedIDs:   []string{"cred_opencode_console"},
			wantAbsentSecrets: []string{testOpenCodeGoKeySecret},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = tc.sourceList
			state.exportPayload = tc.exportPayload
			opts := f.options()
			opts.Model = "opencode-go/muse-ember-1.1"
			spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err != nil {
				t.Fatalf("prepareOpenCodeLaunch opencode-go: %v", err)
			}
			t.Cleanup(func() { _ = spec.cleanup() })

			if len(state.calls) != 5 {
				t.Fatalf("calls = %d, want version/source list/export/import/private list", len(state.calls))
			}
			wantSource := []string{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"}
			if !reflect.DeepEqual(state.calls[1].argv, wantSource) {
				t.Errorf("source list argv = %#v, want %#v", state.calls[1].argv, wantSource)
			}
			if parseEnv(t, state.calls[1].env)["OPENCODE_DB"] != f.sourceDB {
				t.Errorf("source list did not use the source DB")
			}
			wantExport := []string{f.exePath, "auth", "export", tc.wantIntegration, "--standalone", "--log-level", "none"}
			if !reflect.DeepEqual(state.calls[2].argv, wantExport) {
				t.Errorf("export argv = %#v, want resolved integration %#v", state.calls[2].argv, wantExport)
			}

			var imported []struct {
				ID            string `json:"id"`
				IntegrationID string `json:"integrationID"`
			}
			if err := json.Unmarshal(state.calls[3].stdinCopy, &imported); err != nil {
				t.Fatalf("import stdin is not credential JSON: %v", err)
			}
			if len(imported) != len(tc.wantImportedIDs) {
				t.Fatalf("imported credentials = %#v, want exact IDs %#v", imported, tc.wantImportedIDs)
			}
			for i, wantID := range tc.wantImportedIDs {
				if imported[i].ID != wantID || imported[i].IntegrationID != tc.wantIntegration {
					t.Errorf("imported credential %d = %q/%q, want %q/%q", i, imported[i].ID, imported[i].IntegrationID, wantID, tc.wantIntegration)
				}
			}
			checkNoSecrets(t, "opencode-go import stdin", string(state.calls[3].stdinCopy), tc.wantAbsentSecrets...)
			requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
			requireZeroed(t, "auth export stdout", state.exportLive)
			requireZeroed(t, "auth import stdin", state.calls[3].stdinLive)

			_, cfg, _ := readOpenCodeSessionConfig(t, filepath.Dir(spec.cwd))
			if cfg.Model != "opencode-go/muse-ember-1.1" {
				t.Errorf("config model = %q, want requested provider/model preserved", cfg.Model)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode-go"); got != "allow" {
				t.Errorf("requested provider.use effect = %q, want allow", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "provider.use", "opencode"); got != "deny" {
				t.Errorf("unrequested provider.use effect = %q, want deny", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", tc.wantIntegration); got != "allow" {
				t.Errorf("resolved bare integration.use effect = %q, want allow", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", tc.wantIntegration+"#acct"); got != "allow" {
				t.Errorf("resolved account integration.use effect = %q, want allow", got)
			}
			otherIntegration := "opencode"
			if tc.wantIntegration == "opencode" {
				otherIntegration = "opencode-go"
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", otherIntegration); got != "deny" {
				t.Errorf("unresolved bare integration.use effect = %q, want deny", got)
			}
			if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.use", otherIntegration+"#acct"); got != "deny" {
				t.Errorf("unresolved account integration.use effect = %q, want deny", got)
			}

			importPolicies := readOpenCodeAuthPolicies(t, filepath.Join(filepath.Dir(spec.cwd), "auth-import-config", "opencode.json"))
			var allows []string
			for _, policy := range importPolicies {
				if policy.Action == "integration.connect" && policy.Effect == "allow" {
					allows = append(allows, policy.Resource)
				}
			}
			if !reflect.DeepEqual(allows, []string{tc.wantIntegration}) {
				t.Errorf("import connect allows = %#v, want exactly %#v", allows, []string{tc.wantIntegration})
			}
		})
	}
}

func TestPrepareOpenCodeLaunchOpenCodeGoEnvOnlyHasNoStoredLoginTyped(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.sourceListPayload = `[
		{"id":"opencode-go","name":"OpenCode Go","connections":[{"type":"env","name":"OPENCODE_API_KEY"}]},
		{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
	]`
	state.exportPayload = `[{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}]`
	opts := f.options()
	opts.Model = "opencode-go/muse-ember-1.1"
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil {
		t.Fatal("prepare succeeded, want typed missing-credential error")
	}
	if !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("err = %v, want errors.Is ErrModelUnavailable", err)
	}
	var unavailable *ModelUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("err = %v, want *ModelUnavailableError", err)
	}
	if unavailable.Model != opts.Model {
		t.Errorf("ModelUnavailableError.Model = %q, want original %q", unavailable.Model, opts.Model)
	}
	for _, want := range []string{"provider opencode-go", "no stored usable credential", "integration opencode-go"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("typed error %q does not contain %q", err, want)
		}
	}
	if strings.Contains(err.Error(), "OPENCODE_API_KEY") {
		t.Errorf("typed error %q contains environment metadata", err)
	}
	if len(state.calls) != 3 {
		t.Fatalf("calls = %d, want version/source list/export; classification must reuse redacted metadata", len(state.calls))
	}
	wantExport := []string{f.exePath, "auth", "export", "opencode-go", "--standalone", "--log-level", "none"}
	if !reflect.DeepEqual(state.calls[2].argv, wantExport) {
		t.Errorf("export argv = %#v, want direct Go integration %#v", state.calls[2].argv, wantExport)
	}
	for _, call := range state.calls {
		if len(call.argv) >= 3 && call.argv[1] == "auth" && call.argv[2] == "import" {
			t.Fatal("auth import ran without a stored usable credential")
		}
	}
	checkNoSecrets(t, "typed opencode-go error", err.Error(), testOpenCodeAuthSecrets...)
	requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchOpenCodeGoMalformedSourceListStaysOrdinary(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.sourceListPayload = `[{"id":"opencode-go"`
	opts := f.options()
	opts.Model = "opencode-go/muse-ember-1.1"
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "auth list") {
		t.Fatalf("err = %v, want malformed source auth list failure", err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Errorf("malformed source metadata must not match ErrModelUnavailable: %v", err)
	}
	if len(state.calls) != 2 {
		t.Errorf("calls = %d, want version/source list only; export must not start", len(state.calls))
	}
	checkNoSecrets(t, "malformed opencode-go source error", err.Error(), testOpenCodeAuthSecrets...)
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchOpenCodeGoRejectsUnrelatedExportWithoutFallback(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.sourceListPayload = `[
		{"id":"opencode","name":"OpenCode","connections":[{"type":"credential","id":"cred_opencode_console","label":"Console","method":"oauth"}]},
		{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_other","label":"other","method":"key"}]}
	]`
	state.exportPayload = `[{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}]`
	opts := f.options()
	opts.Model = "opencode-go/muse-ember-1.1"
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "does not match source auth metadata") {
		t.Fatalf("err = %v, want source/export metadata mismatch", err)
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Errorf("unrelated export must not silently become a model fallback: %v", err)
	}
	if len(state.calls) != 3 {
		t.Errorf("calls = %d, want version/source list/export only; import must not start", len(state.calls))
	}
	checkNoSecrets(t, "unrelated export error", err.Error(), testOpenCodeAuthSecrets...)
	requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
	requireZeroed(t, "auth export stdout", state.exportLive)
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchOpenCodeGoSourceListTypedFailures(t *testing.T) {
	cases := []struct {
		name  string
		cause error
		check func(error) bool
	}{
		{
			name:  "context canceled",
			cause: errors.Join(context.Canceled, errors.New("raw "+testOpenCodeSourceMarker)),
			check: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			name:  "group kill failure",
			cause: errors.Join(errors.New("raw "+testOpenCodeSourceMarker), &tools.GroupKillError{Err: errors.New("kill " + testOpenCodeSourceMarker)}),
			check: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = testOpenCodeSourceOtherUsable
			baseRun := state.run(t)
			listAttempts := 0
			run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
				if isOpenCodeAuthCall(c, "list") && parseEnv(t, c.Env)["OPENCODE_DB"] == f.sourceDB {
					listAttempts++
					return tools.CmdResult{Stdout: []byte(testOpenCodeAccessSecret), Stderr: []byte(testOpenCodeRefreshSecret)}, tc.cause
				}
				return baseRun(ctx, c)
			}
			opts := f.options()
			opts.Model = "opencode-go/muse-ember-1.1"
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, run, openCodeTestCatalog(t))
			if err == nil {
				t.Fatal("prepare succeeded, want source list failure")
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("source list failure %v must not match ErrModelUnavailable", err)
			}
			if !tc.check(err) {
				t.Errorf("err = %v, want original typed failure preserved", err)
			}
			if len(state.calls) != 1 {
				t.Errorf("recorded calls = %d, want version only; failed metadata probe must not export", len(state.calls))
			}
			if listAttempts != 1 {
				t.Errorf("source list attempts = %d, want exactly one; failed metadata must not be retried", listAttempts)
			}
			for _, raw := range []string{testOpenCodeSourceMarker, testOpenCodeAccessSecret, testOpenCodeRefreshSecret} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q contains raw metadata or secret %q", err, raw)
				}
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}
}

func TestPrepareOpenCodeLaunchModellessSourceListFailureDoesNotExport(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := testOpenCodeModellessState(t, f)
	stdout := []byte("partial " + testOpenCodeAccessSecret)
	stderr := []byte("failure " + testOpenCodeRefreshSecret)
	state.sourceListResult = &tools.CmdResult{Stdout: stdout, Stderr: stderr, ExitCode: 7}
	opts := f.options()
	opts.Model = ""
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err == nil || !strings.Contains(err.Error(), "source auth list failed with exit status 7") {
		t.Fatalf("err = %v, want source auth list failure", err)
	}
	checkNoSecrets(t, "source list failure error", err.Error(), testOpenCodeAuthSecrets...)
	requireZeroed(t, "failed source auth list stdout", stdout)
	requireZeroed(t, "failed source auth list stderr", stderr)
	if len(state.calls) != 2 {
		t.Fatalf("calls = %d, want version/source list only; export must not start", len(state.calls))
	}
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
	if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
		t.Errorf("source list failure changed source DB: %q, %v", sourceAfter, readErr)
	}
}

func TestPrepareOpenCodeLaunchModellessRejectsSourceExportIdentityMismatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		{
			name: "visible credential missing from export",
			payload: testOpenCodeExportWithout(t,
				testOpenCodeModellessExportPayload, "cred_opencode_default"),
			want: "does not match source auth metadata",
		},
		{
			name: "visible credential duplicated in export",
			payload: testOpenCodeExportWithDuplicate(t,
				testOpenCodeModellessExportPayload, "cred_opencode_default"),
			want: "duplicate credential",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := testOpenCodeModellessState(t, f)
			state.exportPayload = tc.payload
			opts := f.options()
			opts.Model = ""
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			for _, call := range state.calls {
				if len(call.argv) >= 3 && call.argv[1] == "auth" && call.argv[2] == "import" {
					t.Fatalf("auth import ran despite source/export identity mismatch")
				}
			}
			checkNoSecrets(t, "identity mismatch error", err.Error(), testOpenCodeAuthSecrets...)
			requireZeroed(t, "source visibility auth list stdout", state.sourceListLive)
			requireZeroed(t, "auth export stdout", state.exportLive)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}
}

func openCodeSessionLockHeld(t *testing.T, root string) bool {
	t.Helper()
	path := filepath.Join(root, openCodeSessionLockName)
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("session lock marker missing: %v", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("session lock marker mode = %v, want regular 0600", st.Mode())
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("open session lock marker: %v", err)
	}
	defer unix.Close(fd)
	err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		_ = unix.Flock(fd, unix.LOCK_UN)
		return false
	}
	if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("probe session lock: %v", err)
	}
	return true
}

func TestPrepareOpenCodeLaunchLocksBeforeAuthAndReleasesAfterCleanup(t *testing.T) {
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	baseRun := state.run(t)
	calls := 0
	run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		root := filepath.Dir(c.Dir)
		if !openCodeSessionLockHeld(t, root) {
			t.Fatalf("call %d ran without the session root lock held", calls)
		}
		calls++
		return baseRun(ctx, c)
	}
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if calls != 4 {
		t.Errorf("locked calls = %d, want version/export/import/list", calls)
	}
	root := filepath.Dir(spec.cwd)
	if !openCodeSessionLockHeld(t, root) {
		t.Errorf("session root lock was released before cleanup")
	}
	if err := spec.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Errorf("private root still exists after cleanup: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
}

func TestPrepareOpenCodeLaunchFailureCleanupAndSanitizedErrors(t *testing.T) {
	secretOut := []byte("partial " + testOpenCodeAccessSecret)
	secretErr := []byte("failure " + testOpenCodeRefreshSecret)
	cases := []struct {
		name             string
		setup            func(*openCodeRunnerState)
		want             string
		usesSecretOutput bool
	}{
		{
			name: "version nonzero",
			setup: func(s *openCodeRunnerState) {
				s.versionResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 7}
			},
			want:             "version check failed",
			usesSecretOutput: true,
		},
		{
			name: "unstable version",
			setup: func(s *openCodeRunnerState) {
				s.versionOutput = "2.5.0-beta.1\n"
			},
			want: "isn't supported",
		},
		{
			name: "old version",
			setup: func(s *openCodeRunnerState) {
				s.versionOutput = "2.2.5\n"
			},
			want: "2.2.6 or newer",
		},
		{
			name: "export invalid json",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = `[{"id":`
			},
			want: "not valid credential JSON",
		},
		{
			name: "export no scoped login",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = `[]`
			},
			want: "no stored OpenCode login",
		},
		{
			name: "export nonzero",
			setup: func(s *openCodeRunnerState) {
				s.exportResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 9}
			},
			want:             "auth export failed",
			usesSecretOutput: true,
		},
		{
			name: "import nonzero",
			setup: func(s *openCodeRunnerState) {
				s.importResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 10}
			},
			want:             "auth import failed",
			usesSecretOutput: true,
		},
		{
			name: "import did not write credentials",
			setup: func(s *openCodeRunnerState) {
				s.createDB = false
			},
			want: "credential count does not match",
		},
		{
			name: "private db wrong mode",
			setup: func(s *openCodeRunnerState) {
				s.dbMode = 0o644
			},
			want: "private login database has mode",
		},
		{
			name: "auth list nonzero",
			setup: func(s *openCodeRunnerState) {
				s.listResult = &tools.CmdResult{Stdout: secretOut, Stderr: secretErr, ExitCode: 11}
			},
			want:             "auth list failed",
			usesSecretOutput: true,
		},
		{
			name: "auth list malformed",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":`
			},
			want: "auth list is not valid metadata JSON",
		},
		{
			name: "auth list missing credential",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"}]}]`
			},
			want: "credential count does not match",
		},
		{
			name: "auth list unexpected credential",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},{"type":"credential","id":"cred_plan","label":"backup plan","method":"key"},{"type":"credential","id":"cred_extra","label":"extra","method":"key"}]}]`
			},
			want: "unexpected credential metadata",
		},
		{
			name: "auth list wrong credential method",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},{"type":"credential","id":"cred_plan","label":"backup plan","method":"oauth"}]}]`
			},
			want: "unexpected credential metadata",
		},
		{
			name: "auth list env connection",
			setup: func(s *openCodeRunnerState) {
				s.listPayload = `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"},{"type":"credential","id":"cred_plan","label":"backup plan","method":"key"},{"type":"env","name":"ANTHROPIC_API_KEY"}]}]`
			},
			want: "environment credential",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			copy(secretOut, "partial "+testOpenCodeAccessSecret)
			copy(secretErr, "failure "+testOpenCodeRefreshSecret)
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			tc.setup(state)
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("prepare succeeded, want failure containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("auth/process failure %v must not match ErrModelUnavailable", err)
			}
			checkNoSecrets(t, "failure error", err.Error(), testOpenCodeAuthSecrets...)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("failure changed source DB: %q, %v", sourceAfter, readErr)
			}
			if tc.usesSecretOutput {
				requireZeroed(t, "version/export/import stdout override", secretOut)
				requireZeroed(t, "version/export/import stderr override", secretErr)
			}
			for _, call := range state.calls {
				requireZeroed(t, "stdin after failure", call.stdinLive)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchInvalidModelShapeIsTypedUnavailable(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  string
	}{
		{model: "anthropic", want: "must be provider/model"},
		{model: "/model", want: "must be provider/model"},
		{model: "provider/", want: "must be provider/model"},
		{model: "provider/model#", want: "invalid OpenCode model variant"},
		{model: "provider/model#x#y", want: "invalid OpenCode model variant"},
		{model: "evil*/model", want: "safe integration ID"},
		{model: "-provider/model", want: "invalid OpenCode model reference"},
		{model: "provider/model x", want: "invalid OpenCode model reference"},
	} {
		t.Run(strconv.Quote(tc.model), func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			opts := f.options()
			opts.Model = tc.model
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("invalid model %q was accepted", tc.model)
			}
			if !errors.Is(err, ErrModelUnavailable) {
				t.Errorf("err = %v, want errors.Is ErrModelUnavailable for invalid shape", err)
			}
			var unavailable *ModelUnavailableError
			if !errors.As(err, &unavailable) {
				t.Errorf("err = %v, want *ModelUnavailableError", err)
			} else {
				if unavailable.Model != tc.model {
					t.Errorf("ModelUnavailableError.Model = %q, want original %q", unavailable.Model, tc.model)
				}
				if unavailable.Err == nil {
					t.Errorf("ModelUnavailableError.Err is nil, want generic shape reason")
				}
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %q does not contain generic reason %q", err, tc.want)
			}
			if len(state.calls) != 0 {
				t.Errorf("process calls = %d, want zero for invalid model shape", len(state.calls))
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}
}

func isOpenCodeAuthCall(c tools.Cmd, verb string) bool {
	return len(c.Argv) >= 3 && c.Argv[1] == "auth" && c.Argv[2] == verb
}

func requireOpenCodeSourceProbeCall(t *testing.T, f *openCodeTestFixture, state *openCodeRunnerState) {
	t.Helper()
	if len(state.calls) != 3 {
		t.Fatalf("calls = %d, want version/export/source auth list", len(state.calls))
	}
	call := state.calls[2]
	wantArgv := []string{f.exePath, "auth", "list", "--format", "json", "--standalone", "--log-level", "none"}
	if !reflect.DeepEqual(call.argv, wantArgv) {
		t.Errorf("source auth list argv = %#v, want %#v", call.argv, wantArgv)
	}
	if call.maxOutput != openCodeAuthMaxBytes || !call.reapGroup {
		t.Errorf("source auth list maxOutput/reapGroup = %d/%v", call.maxOutput, call.reapGroup)
	}
	env := parseEnv(t, call.env)
	if env["OPENCODE_DB"] != f.sourceDB {
		t.Errorf("source auth list OPENCODE_DB = %q, want source %q", env["OPENCODE_DB"], f.sourceDB)
	}
	root := filepath.Dir(call.dir)
	if !strings.HasPrefix(filepath.Base(root), openCodeSessionMemoryPrefix) {
		t.Errorf("source auth list root %q does not use the private prefix", root)
	}
	readConfigPath := filepath.Join(root, "auth-read-config", "opencode.json")
	if env["OPENCODE_CONFIG_DIR"] != filepath.Join(root, "auth-read-config") || env["OPENCODE_CONFIG"] != readConfigPath {
		t.Errorf("source auth list config = %q/%q, want read-only auth config", env["OPENCODE_CONFIG_DIR"], env["OPENCODE_CONFIG"])
	}
}

func TestPrepareOpenCodeLaunchAbsentProviderModelIsTypedUnavailable(t *testing.T) {
	const otherProviderExport = `[{"id":"cred_other","integrationID":"openai","label":"other","active":true,"value":{"type":"key","key":"` + testOpenCodeOtherKeySecret + `"}}]`
	const selectedExternalExport = `[{"id":"cred_ext","integrationID":"anthropic","label":"external","active":true,"value":{"type":"external","methodID":"keychain"}}]`
	cases := []struct {
		name  string
		setup func(*openCodeRunnerState)
	}{
		{
			name: "export fails for absent provider",
			setup: func(s *openCodeRunnerState) {
				s.exportResult = &tools.CmdResult{ExitCode: 5}
				s.sourceListPayload = testOpenCodeSourceOtherUsable
			},
		},
		{
			name: "export returns only another provider",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = otherProviderExport
				s.sourceListPayload = testOpenCodeSourceOtherUsable
			},
		},
		{
			name: "selected integration only external",
			setup: func(s *openCodeRunnerState) {
				s.exportPayload = selectedExternalExport
				s.sourceListPayload = testOpenCodeSourceSelectedExternalOtherUsable
			},
		},
		{
			name: "selected integration only env",
			setup: func(s *openCodeRunnerState) {
				s.exportResult = &tools.CmdResult{ExitCode: 5}
				s.sourceListPayload = testOpenCodeSourceSelectedEnvOtherUsable
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			tc.setup(state)
			opts := f.options()
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("prepare succeeded, want typed missing-provider error")
			}
			if !errors.Is(err, ErrModelUnavailable) {
				t.Fatalf("err = %v, want errors.Is ErrModelUnavailable", err)
			}
			var unavailable *ModelUnavailableError
			if !errors.As(err, &unavailable) {
				t.Fatalf("err = %v, want *ModelUnavailableError", err)
			}
			if unavailable.Model != opts.Model {
				t.Errorf("ModelUnavailableError.Model = %q, want original %q", unavailable.Model, opts.Model)
			}
			if unavailable.Err == nil {
				t.Errorf("ModelUnavailableError.Err is nil, want generic provider reason")
			}
			requireOpenCodeSourceProbeCall(t, f, state)
			requireZeroed(t, "source auth list stdout", state.sourceListLive)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("source DB changed: %q, %v", sourceAfter, readErr)
			}
			for _, raw := range append([]string{testOpenCodeSourceMarker}, testOpenCodeAuthSecrets...) {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("typed error %q contains raw metadata or secret %q", err, raw)
				}
			}
		})
	}
}

func TestPrepareOpenCodeLaunchCleanupFailureDisablesModelFallback(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can traverse the chmodded cleanup victim")
	}
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.sourceDB = f.sourceDB
	state.exportResult = &tools.CmdResult{ExitCode: 5}
	state.sourceListPayload = testOpenCodeSourceOtherUsable
	baseRun := state.run(t)
	var root string
	run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		if len(c.Argv) >= 3 && c.Argv[1] == "auth" && c.Argv[2] == "list" && parseEnv(t, c.Env)["OPENCODE_DB"] == f.sourceDB {
			root = filepath.Dir(c.Dir)
			// auth-read-config always holds its opencode.json before the probe runs, unlike the
			// session config directory which is written only after credential seeding succeeds.
			victim := filepath.Join(root, "auth-read-config")
			if err := os.Chmod(victim, 0); err != nil {
				t.Fatalf("chmod cleanup victim: %v", err)
			}
		}
		return baseRun(ctx, c)
	}
	restore := func() {
		if root == "" {
			return
		}
		_ = os.Chmod(filepath.Join(root, "auth-read-config"), 0o700)
		_ = os.RemoveAll(root)
	}
	t.Cleanup(restore)

	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
	if err == nil {
		t.Fatal("prepare succeeded, want missing-provider error with cleanup failure")
	}
	if errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("unproven prepare cleanup still permits stale-model fallback: %v", err)
	}
	var unavailable *ModelUnavailableError
	if errors.As(err, &unavailable) {
		t.Fatalf("unproven prepare cleanup retains typed model unavailable: %v", err)
	}
	if !strings.Contains(err.Error(), "no stored usable credential") || !strings.Contains(err.Error(), "provider anthropic") {
		t.Fatalf("prepare error lost safe missing-provider diagnostic: %v", err)
	}
	if !strings.Contains(err.Error(), "clean up OpenCode private session") || !errors.Is(err, unix.EACCES) {
		t.Fatalf("prepare error hides cleanup failure identity or context: %v", err)
	}
	if root == "" {
		t.Fatal("source probe did not expose the private root for the cleanup mutation")
	}
	if _, statErr := os.Lstat(root); statErr != nil {
		t.Fatalf("cleanup mutation did not leave an unproven private root: %v", statErr)
	}
	restore()
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
}

func TestPrepareOpenCodeLaunchAbsentProviderOrdinaryFailures(t *testing.T) {
	cases := []struct {
		name   string
		source string
		setup  func(*openCodeRunnerState)
	}{
		{name: "selected usable refutes absence", source: testOpenCodeSourceSelectedAndOtherUsable},
		{name: "no other usable account", source: testOpenCodeSourceOtherExternalOnly},
		{name: "no stored accounts", source: `[]`},
		{name: "other account only env", source: testOpenCodeSourceOtherEnvOnly},
		{name: "malformed source list", source: `[{"id":"` + testOpenCodeSourceMarker},
		{name: "missing integration name", source: `[{"id":"openai","name":"","connections":[{"type":"credential","id":"c","label":"l","method":"key"}]}]`},
		{name: "missing connections", source: `[{"id":"openai","name":"OpenAI","connections":null}]`},
		{name: "unknown connection type", source: testOpenCodeSourceUnknownType},
		{name: "unknown credential method", source: testOpenCodeSourceUnknownMethod},
		{name: "duplicate integration never proves absence", source: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"c1","label":"one","method":"key"}]},{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"c2","label":"two","method":"key"}]}]`},
		{name: "duplicate credential never proves absence", source: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"same","label":"one","method":"key"},{"type":"credential","id":"same","label":"two","method":"key"}]}]`},
		{
			name: "source list nonzero",
			setup: func(s *openCodeRunnerState) {
				s.sourceListResult = &tools.CmdResult{Stdout: []byte(testOpenCodeSourceMarker), Stderr: []byte(testOpenCodeSourceMarker), ExitCode: 7}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = tc.source
			state.exportResult = &tools.CmdResult{ExitCode: 5}
			if tc.setup != nil {
				tc.setup(state)
			}
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
			if err == nil || err.Error() != "agent: OpenCode auth export failed with exit status 5" {
				t.Fatalf("err = %v, want original generic export failure", err)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("ordinary failure %v must not match ErrModelUnavailable", err)
			}
			requireOpenCodeSourceProbeCall(t, f, state)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if state.sourceListLive != nil {
				requireZeroed(t, "source auth list stdout", state.sourceListLive)
			}
			if strings.Contains(err.Error(), testOpenCodeSourceMarker) {
				t.Errorf("error %q contains raw source metadata", err)
			}
		})
	}

	for _, probe := range []struct {
		name  string
		err   error
		typed func(error) bool
	}{
		{name: "source list runner error keeps original failure", err: errors.New("network diagnostic " + testOpenCodeSourceMarker)},
		{
			name:  "source list canceled preserves typed error",
			err:   errors.Join(context.Canceled, errors.New("raw "+testOpenCodeSourceMarker)),
			typed: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			name:  "source list timeout preserves typed error",
			err:   errors.Join(context.DeadlineExceeded, errors.New("raw "+testOpenCodeSourceMarker)),
			typed: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		},
		{
			name: "source list group kill preserves typed error",
			err:  errors.Join(errors.New("raw "+testOpenCodeSourceMarker), &tools.GroupKillError{Err: errors.New("kill " + testOpenCodeSourceMarker)}),
			typed: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
		},
	} {
		t.Run(probe.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = testOpenCodeSourceOtherUsable
			baseRun := state.run(t)
			run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
				res, err := baseRun(ctx, c)
				if isOpenCodeAuthCall(c, "list") {
					return tools.CmdResult{Stdout: []byte(testOpenCodeSourceMarker), Stderr: []byte(testOpenCodeSourceMarker)}, probe.err
				}
				if isOpenCodeAuthCall(c, "export") {
					res.ExitCode = 5
				}
				return res, err
			}
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
			if err == nil || !strings.Contains(err.Error(), "agent: OpenCode auth export failed with exit status 5") {
				t.Fatalf("err = %v, want original export failure preserved", err)
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("source list probe failure %v must not match ErrModelUnavailable", err)
			}
			if probe.typed == nil {
				if err.Error() != "agent: OpenCode auth export failed with exit status 5" {
					t.Errorf("generic probe failure err = %q, want original error only", err)
				}
			} else if !probe.typed(err) {
				t.Errorf("probe typed error was discarded from %v", err)
			}
			if len(state.calls) != 3 {
				t.Errorf("calls = %d, want version/export/source auth list", len(state.calls))
			}
			for _, raw := range []string{testOpenCodeSourceMarker, testOpenCodeOtherKeySecret} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q contains raw source metadata or secret %q", err, raw)
				}
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("source DB changed: %q, %v", sourceAfter, readErr)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchAbsentProviderSkipsSourceListOnTypedFailures(t *testing.T) {
	cases := []struct {
		name  string
		cause error
		check func(error) bool
	}{
		{
			name:  "context canceled",
			cause: errors.Join(context.Canceled, errors.New("raw "+testOpenCodeSourceMarker)),
			check: func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			name:  "context deadline",
			cause: errors.Join(context.DeadlineExceeded, errors.New("raw "+testOpenCodeSourceMarker)),
			check: func(err error) bool { return errors.Is(err, context.DeadlineExceeded) },
		},
		{
			name:  "group kill failure",
			cause: errors.Join(errors.New("raw "+testOpenCodeSourceMarker), &tools.GroupKillError{Err: errors.New("kill " + testOpenCodeSourceMarker)}),
			check: func(err error) bool {
				var killErr *tools.GroupKillError
				return errors.As(err, &killErr)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeTestFixture(t)
			state := newOpenCodeRunnerState()
			state.sourceDB = f.sourceDB
			state.sourceListPayload = testOpenCodeSourceOtherUsable
			baseRun := state.run(t)
			run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
				res, err := baseRun(ctx, c)
				if isOpenCodeAuthCall(c, "export") {
					return tools.CmdResult{Stdout: []byte(testOpenCodeAccessSecret), Stderr: []byte(testOpenCodeRefreshSecret)}, tc.cause
				}
				return res, err
			}
			_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
			if err == nil {
				t.Fatalf("prepare succeeded, want export failure")
			}
			if errors.Is(err, ErrModelUnavailable) {
				t.Errorf("context/group failure %v must not match ErrModelUnavailable", err)
			}
			if !tc.check(err) {
				t.Errorf("err = %v, want original typed failure preserved", err)
			}
			if len(state.calls) != 2 {
				t.Errorf("calls = %d, want version/export only; source auth list must not run", len(state.calls))
			}
			for _, raw := range []string{testOpenCodeSourceMarker, testOpenCodeAccessSecret, testOpenCodeRefreshSecret} {
				if strings.Contains(err.Error(), raw) {
					t.Errorf("error %q contains raw metadata or secret %q", err, raw)
				}
			}
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
			if sourceAfter, readErr := os.ReadFile(f.sourceDB); readErr != nil || string(sourceAfter) != "original-login-db-marker" {
				t.Errorf("source DB changed: %q, %v", sourceAfter, readErr)
			}
		})
	}
}

func TestPrepareOpenCodeLaunchReportsCleanupFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permission-based cleanup failure")
	}
	f := newOpenCodeTestFixture(t)
	state := newOpenCodeRunnerState()
	state.listPayload = "[]\n"
	baseRun := state.run(t)
	run := func(ctx context.Context, c tools.Cmd) (tools.CmdResult, error) {
		res, err := baseRun(ctx, c)
		if len(c.Argv) == 2 && c.Argv[1] == "--version" {
			root := filepath.Dir(c.Dir)
			t.Cleanup(func() {
				_ = os.Chmod(root, 0o700)
				_ = os.RemoveAll(root)
			})
			if chmodErr := os.Chmod(root, 0o500); chmodErr != nil {
				t.Fatalf("chmod private root for cleanup failure: %v", chmodErr)
			}
		}
		return res, err
	}
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), run, openCodeTestCatalog(t))
	if err == nil {
		t.Fatalf("prepare succeeded, want auth list verification failure")
	}
	for _, want := range []string{"credential count does not match", "clean up OpenCode private session"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
	for _, root := range openCodeSessionRoots(t, f.memoryRoot) {
		if openCodeSessionLockHeld(t, root) {
			t.Errorf("cleanup failure left the session root locked instead of releasing it")
		}
		if err := os.Chmod(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrepareOpenCodeLaunchRejectsMissingSourceAndRuntimeFallback(t *testing.T) {
	t.Run("missing source db", func(t *testing.T) {
		f := newOpenCodeTestFixture(t)
		if err := os.Remove(f.sourceDB); err != nil {
			t.Fatal(err)
		}
		state := newOpenCodeRunnerState()
		_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
		if err == nil || !strings.Contains(err.Error(), "isn't logged in") {
			t.Fatalf("err = %v, want not logged in", err)
		}
		if errors.Is(err, ErrModelUnavailable) {
			t.Errorf("missing login must not match ErrModelUnavailable: %v", err)
		}
		if len(state.calls) != 0 {
			t.Errorf("CLI ran before source login validation")
		}
		requireNoOpenCodeSessionRoots(t, f.memoryRoot)
	})
	t.Run("memory source db", func(t *testing.T) {
		f := newOpenCodeTestFixture(t)
		opts := f.options()
		opts.Env = append(opts.Env, "OPENCODE_DB=:memory:")
		state := newOpenCodeRunnerState()
		_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
		if err == nil || !strings.Contains(err.Error(), "isn't logged in") {
			t.Fatalf("err = %v, want not logged in", err)
		}
		if len(state.calls) != 0 {
			t.Errorf("CLI ran before source login validation")
		}
	})
	t.Run("no nontmpfs fallback", func(t *testing.T) {
		f := newOpenCodeTestFixture(t)
		bad, err := os.MkdirTemp(".", "opencode-nontmpfs-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(bad) })
		bad, err = filepath.Abs(bad)
		if err != nil {
			t.Fatal(err)
		}
		if verifyMemoryDir(bad) == nil {
			t.Skip("package directory is memory-backed, so no non-tmpfs control is available")
		}
		opts := f.options()
		opts.Env = replaceEnv(opts.Env, "XDG_RUNTIME_DIR", bad)
		state := newOpenCodeRunnerState()
		_, err = prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
		if err == nil || !strings.Contains(err.Error(), "tmpfs") {
			t.Fatalf("err = %v, want tmpfs rejection", err)
		}
		if len(state.calls) != 0 {
			t.Errorf("CLI ran before private tmpfs validation")
		}
	})
}

func TestOpenCodeModelReference(t *testing.T) {
	cases := []struct {
		name         string
		model        string
		wantProvider string
		wantModel    string
		wantErr      bool
	}{
		{name: "empty"},
		{name: "provider model", model: "anthropic/claude", wantProvider: "anthropic", wantModel: "anthropic/claude"},
		{name: "variant stripped for ACP validation", model: "openai/gpt#high", wantProvider: "openai", wantModel: "openai/gpt"},
		{name: "model slash", model: "host/model/with-slash", wantProvider: "host", wantModel: "host/model/with-slash"},
		{name: "safe provider punctuation", model: "z.ai-pro_v2/model", wantProvider: "z.ai-pro_v2", wantModel: "z.ai-pro_v2/model"},
		{name: "missing slash", model: "anthropic", wantErr: true},
		{name: "empty provider", model: "/model", wantErr: true},
		{name: "empty model", model: "provider/", wantErr: true},
		{name: "empty variant", model: "provider/model#", wantErr: true},
		{name: "double variant", model: "provider/model#x#y", wantErr: true},
		{name: "star provider glob", model: "pro*vider/model", wantErr: true},
		{name: "question provider glob", model: "pro?vider/model", wantErr: true},
		{name: "bracket provider glob", model: "pro[vider/model", wantErr: true},
		{name: "brace provider glob", model: "pro}vider/model", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			provider, model, err := openCodeModelReference(tc.model)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("got provider/model %q/%q, want error", provider, model)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if provider != tc.wantProvider || model != tc.wantModel {
				t.Errorf("got %q/%q, want %q/%q", provider, model, tc.wantProvider, tc.wantModel)
			}
		})
	}
}

func TestScopeOpenCodeAuthExportSchemaAndScope(t *testing.T) {
	t.Run("scopes stored accounts and preserves legacy key shape", func(t *testing.T) {
		out, metadata, err := scopeOpenCodeAuthExport([]byte(testOpenCodeExportPayload), "anthropic", nil)
		if err != nil {
			t.Fatalf("scope export: %v", err)
		}
		defer zeroBytes(out)
		var entries []map[string]json.RawMessage
		if err := json.Unmarshal(out, &entries); err != nil {
			t.Fatal(err)
		}
		if len(entries) != 2 {
			t.Fatalf("scoped entries = %d, want oauth and key", len(entries))
		}
		wantMetadata := []openCodeScopedCredential{
			{id: "cred_oauth", integrationID: "anthropic", method: "oauth", active: true},
			{id: "cred_plan", integrationID: "anthropic", method: "key"},
		}
		if !reflect.DeepEqual(metadata, wantMetadata) {
			t.Errorf("scoped metadata = %#v", metadata)
		}
		if !bytes.Contains(entries[1]["value"], []byte(`"configuration"`)) {
			t.Errorf("legacy key configuration field was not preserved for V2.5 import compatibility")
		}
		checkNoSecrets(t, "scoped export", string(out), testOpenCodeOtherKeySecret)
	})

	t.Run("visible intersection rejects method and active mismatches", func(t *testing.T) {
		payload := `[{"id":"cred_visible","integrationID":"openai","label":"default","active":true,"value":{"type":"key","key":"malformed-secret-never-leak"}}]`
		for _, tc := range []struct {
			name      string
			method    string
			effective bool
		}{
			{name: "method", method: "oauth", effective: true},
			{name: "external method", method: "external", effective: true},
			{name: "active", method: "key", effective: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				visible := &openCodeAuthListData{credentials: []openCodeListedCredential{{id: "cred_visible", integrationID: "openai", method: tc.method, effective: tc.effective}}}
				if _, _, err := scopeOpenCodeAuthExport([]byte(payload), "", visible); err == nil || !strings.Contains(err.Error(), "does not match source auth metadata") {
					t.Fatalf("err = %v, want source/export mismatch", err)
				}
			})
		}
	})

	t.Run("visible intersection drops unregistered rows and requires visible rows", func(t *testing.T) {
		payload := `[
			{"id":"cred_hidden","integrationID":"retired-provider","label":"stale","active":false,"value":{"type":"key","key":"malformed-secret-never-leak"}},
			{"id":"cred_visible","integrationID":"openai","label":"default","active":true,"value":{"type":"key","key":"malformed-secret-never-leak"}}
		]`
		visible := &openCodeAuthListData{credentials: []openCodeListedCredential{{id: "cred_visible", integrationID: "openai", method: "key", effective: true}}}
		out, metadata, err := scopeOpenCodeAuthExport([]byte(payload), "", visible)
		if err != nil {
			t.Fatalf("scope visible intersection: %v", err)
		}
		defer zeroBytes(out)
		if len(metadata) != 1 || metadata[0].id != "cred_visible" {
			t.Fatalf("metadata = %#v, want only the visible registered credential", metadata)
		}
		visible.credentials = append(visible.credentials, openCodeListedCredential{id: "cred_missing", integrationID: "zai-coding-plan", method: "key", effective: true})
		if _, _, err := scopeOpenCodeAuthExport([]byte(payload), "", visible); err == nil || !strings.Contains(err.Error(), "does not match source auth metadata") {
			t.Fatalf("err = %v, want missing visible credential rejection", err)
		}
	})

	malformed := []struct {
		name    string
		payload string
	}{
		{"not array", `{}`},
		{"trailing data", `[] x`},
		{"missing active", `[{"id":"c","integrationID":"anthropic","label":"x","value":{"type":"key","key":"malformed-secret-never-leak"}}]`},
		{"unknown entry field", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"extra":1,"value":{"type":"key","key":"malformed-secret-never-leak"}}]`},
		{"unsupported type", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"token","token":"malformed-secret-never-leak"}}]`},
		{"unknown oauth field", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"oauth","methodID":"m","refresh":"malformed-secret-never-leak","access":"malformed-secret-never-leak","expires":1,"extra":1}}]`},
		{"missing oauth refresh", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"oauth","methodID":"m","access":"malformed-secret-never-leak","expires":1}}]`},
		{"secret wrong type", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"key","key":7}}]`},
		{"negative expiry", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"oauth","methodID":"m","refresh":"malformed-secret-never-leak","access":"malformed-secret-never-leak","expires":-1}}]`},
		{"fractional expiry", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"oauth","methodID":"m","refresh":"malformed-secret-never-leak","access":"malformed-secret-never-leak","expires":1.5}}]`},
		{"metadata array", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"key","key":"malformed-secret-never-leak","metadata":[]}}]`},
		{"configuration array", `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"key","key":"malformed-secret-never-leak","configuration":[]}}]`},
	}
	for _, tc := range malformed {
		t.Run("reject "+tc.name, func(t *testing.T) {
			out, _, err := scopeOpenCodeAuthExport([]byte(tc.payload), "anthropic", nil)
			if err == nil {
				zeroBytes(out)
				t.Fatalf("malformed export %q was accepted", tc.name)
			}
			checkNoSecrets(t, "malformed export error", err.Error(), "malformed-secret-never-leak")
		})
	}

	t.Run("inactive scoped login rejected", func(t *testing.T) {
		payload := `[{"id":"c","integrationID":"anthropic","label":"x","active":false,"value":{"type":"key","key":"malformed-secret-never-leak"}}]`
		if _, _, err := scopeOpenCodeAuthExport([]byte(payload), "anthropic", nil); err == nil || !strings.Contains(err.Error(), "active account cannot be preserved") {
			t.Fatalf("err = %v, want inactive rejection", err)
		}
	})
	t.Run("external credential is not imported", func(t *testing.T) {
		payload := `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"external","methodID":"m"}}]`
		if _, _, err := scopeOpenCodeAuthExport([]byte(payload), "anthropic", nil); err == nil || !strings.Contains(err.Error(), "no stored OpenCode login") {
			t.Fatalf("err = %v, want external-only rejection", err)
		}
	})
	t.Run("active external does not activate an inactive stored account", func(t *testing.T) {
		payload := `[
			{"id":"k","integrationID":"anthropic","label":"key","active":false,"value":{"type":"key","key":"malformed-secret-never-leak"}},
			{"id":"x","integrationID":"anthropic","label":"external","active":true,"value":{"type":"external","methodID":"m"}}
		]`
		if _, _, err := scopeOpenCodeAuthExport([]byte(payload), "anthropic", nil); err == nil || !strings.Contains(err.Error(), "active account cannot be preserved") {
			t.Fatalf("err = %v, want active-external rejection", err)
		}
	})
}

func TestVerifyOpenCodeAuthListSchema(t *testing.T) {
	want := []openCodeScopedCredential{
		{id: "cred_oauth", integrationID: "anthropic", method: "oauth", active: true},
		{id: "cred_plan", integrationID: "anthropic", method: "key"},
	}
	t.Run("accepts exact credentials in effective order with optional status", func(t *testing.T) {
		payload := `[{
			"id":"anthropic",
			"name":"Anthropic",
			"connections":[
				{"type":"credential","id":"cred_oauth","label":"main","method":"oauth","status":{"status":"needs_auth","message":"refresh needed"}},
				{"type":"credential","id":"cred_plan","label":"backup plan","method":"key"}
			]
		}]`
		if err := verifyOpenCodeAuthList([]byte(payload), want); err != nil {
			t.Fatalf("exact v2.5 auth list schema rejected: %v", err)
		}
	})
	t.Run("rejects reversed inactive effective account", func(t *testing.T) {
		payload := `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"cred_plan","label":"backup plan","method":"key"},{"type":"credential","id":"cred_oauth","label":"main","method":"oauth"}]}]`
		if err := verifyOpenCodeAuthList([]byte(payload), want); err == nil || !strings.Contains(err.Error(), "did not preserve the active account") {
			t.Fatalf("err = %v, want active account rejection", err)
		}
	})
	for _, typ := range []string{"environment", "health"} {
		t.Run("rejects non-v2.5 connection type "+typ, func(t *testing.T) {
			payload := `[{"id":"anthropic","name":"Anthropic","connections":[{"type":"` + typ + `","name":"ANTHROPIC_API_KEY"}]}]`
			if err := verifyOpenCodeAuthList([]byte(payload), want); err == nil || !strings.Contains(err.Error(), "unsupported connection type") {
				t.Fatalf("err = %v, want unsupported connection type", err)
			}
		})
	}
}

func TestParseOpenCodeAuthListShapeAndRejects(t *testing.T) {
	t.Run("accepts stored and env connection metadata", func(t *testing.T) {
		got, err := parseOpenCodeAuthList([]byte(testOpenCodeModellessSourceList))
		if err != nil {
			t.Fatalf("parse exact v2.5 source shape: %v", err)
		}
		if !got.env {
			t.Errorf("env-only connections were not recognized")
		}
		if len(got.credentials) != 4 {
			t.Fatalf("stored credentials = %d, want 4", len(got.credentials))
		}
		effective := map[string]bool{}
		for _, credential := range got.credentials {
			effective[credential.id] = credential.effective
		}
		for _, id := range []string{"cred_openai_default", "cred_opencode_default", "cred_zai_default"} {
			if !effective[id] {
				t.Errorf("credential %q effective = false, want first stored connection", id)
			}
		}
		if effective["cred_opencode_suprema"] {
			t.Errorf("suprema effective = true, want inactive second stored connection")
		}
	})

	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		{name: "empty", payload: ``, want: "not valid metadata JSON"},
		{name: "null top level", payload: `null`, want: "not valid metadata JSON"},
		{name: "null integration", payload: `[null]`, want: "malformed integration metadata"},
		{name: "empty connections", payload: `[{"id":"openai","name":"OpenAI","connections":[]}]`, want: "malformed integration metadata"},
		{name: "duplicate integration", payload: `[{"id":"openai","name":"OpenAI","connections":[{"type":"env","name":"OPENAI_API_KEY"}]},{"id":"openai","name":"OpenAI","connections":[{"type":"env","name":"OPENAI_API_KEY"}]}]`, want: "duplicate integration metadata"},
		{name: "duplicate credential", payload: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred_same","label":"one","method":"key"},{"type":"credential","id":"cred_same","label":"two","method":"key"}]}]`, want: "duplicate credential metadata"},
		{name: "missing credential label", payload: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred","method":"key"}]}]`, want: "malformed credential metadata"},
		{name: "unknown credential method", payload: `[{"id":"openai","name":"OpenAI","connections":[{"type":"credential","id":"cred","label":"x","method":"token"}]}]`, want: "unsupported credential method"},
		{name: "env before credential", payload: `[{"id":"openai","name":"OpenAI","connections":[{"type":"env","name":"OPENAI_API_KEY"},{"type":"credential","id":"cred","label":"x","method":"key"}]}]`, want: "malformed credential metadata"},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			if _, err := parseOpenCodeAuthList([]byte(tc.payload)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestOpenCodeAuthImportConfigConnectScope(t *testing.T) {
	credentials := []openCodeScopedCredential{
		{id: "cred_oauth", integrationID: "anthropic", method: "oauth"},
		{id: "cred_plan", integrationID: "anthropic", method: "key"},
		{id: "cred_url", integrationID: "https://example.com/.well-known/opencode", method: "key"},
	}
	raw, err := openCodeAuthImportConfig(credentials)
	if err != nil {
		t.Fatalf("openCodeAuthImportConfig: %v", err)
	}
	var cfg struct {
		Policies []openCodeRuleProbe `json:"policies"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	allows := make([]string, 0, 2)
	for _, policy := range cfg.Policies {
		if policy.Action == "integration.connect" && policy.Effect == "allow" {
			allows = append(allows, policy.Resource)
		}
	}
	want := []string{"anthropic", "https://example.com/.well-known/opencode"}
	if !reflect.DeepEqual(allows, want) {
		t.Errorf("connect allows = %#v, want deduplicated exact %#v", allows, want)
	}
	connectRules := make([]openCodeRuleProbe, 0, len(cfg.Policies))
	for _, policy := range cfg.Policies {
		if policy.Action == "integration.connect" {
			connectRules = append(connectRules, policy)
		}
	}
	wantConnectRules := []openCodeRuleProbe{
		{Action: "integration.connect", Resource: "*", Effect: "deny"},
		{Action: "integration.connect", Resource: "anthropic", Effect: "allow"},
		{Action: "integration.connect", Resource: "https://example.com/.well-known/opencode", Effect: "allow"},
	}
	if !reflect.DeepEqual(connectRules, wantConnectRules) {
		t.Errorf("connect rules = %#v, want deny wildcard then exact literal allows", connectRules)
	}
	for _, tc := range []struct {
		resource string
		want     string
	}{
		{resource: "anthropic", want: "allow"},
		{resource: "https://example.com/.well-known/opencode", want: "allow"},
		{resource: "https://exampleXcom/.well-known/opencode", want: "deny"},
		{resource: "https://example.com/.well-known/opencode/evil", want: "deny"},
		{resource: "anthropic-evil", want: "deny"},
		{resource: "openai", want: "deny"},
		{resource: "anything", want: "deny"},
	} {
		if got := openCodeManagedPolicyForTest(cfg.Policies, "integration.connect", tc.resource); got != tc.want {
			t.Errorf("integration.connect %q effect = %q, want %q", tc.resource, got, tc.want)
		}
	}
	for _, policy := range cfg.Policies {
		if policy.Action == "integration.connect" && policy.Effect == "allow" {
			if !openCodeGlobSafeIntegrationID(policy.Resource) {
				t.Errorf("connect allow resource %q is not glob-safe", policy.Resource)
			}
		}
	}
	for _, bad := range []string{"", "*", "?", "evil*", "evil?", "evil[one]", "evil{one}", `evil\one`, "evil one", "evil\none", "evil\tone", "evil\x00one"} {
		t.Run("rejects unsafe integration "+strconv.Quote(bad), func(t *testing.T) {
			unsafe := append([]openCodeScopedCredential{}, credentials...)
			unsafe[0].integrationID = bad
			if _, err := openCodeAuthImportConfig(unsafe); err == nil {
				t.Fatalf("integration ID %q accepted as a policy resource", bad)
			}
		})
	}
}

func TestRunOpenCodeCommandBoundsAndOutput(t *testing.T) {
	t.Run("stdin over cap rejected before spawn", func(t *testing.T) {
		called := false
		_, err := runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			called = true
			return tools.CmdResult{}, nil
		}, "/bin/opencode", []string{"auth", "import"}, nil, "/", make([]byte, openCodeAuthMaxBytes+1), "auth import")
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("err = %v, want stdin bound error", err)
		}
		if called {
			t.Errorf("process ran with oversized stdin")
		}
	})
	t.Run("stdout drop rejected", func(t *testing.T) {
		secret := []byte(testOpenCodeAccessSecret)
		_, err := runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			return tools.CmdResult{Stdout: secret, StdoutDropped: 1}, nil
		}, "/bin/opencode", []string{"auth", "export"}, nil, "/", nil, "auth export")
		if err == nil || !strings.Contains(err.Error(), "incomplete or too large") {
			t.Fatalf("err = %v, want output bound error", err)
		}
		requireZeroed(t, "dropped stdout", secret)
	})
	t.Run("output incomplete rejected", func(t *testing.T) {
		_, err := runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			return tools.CmdResult{OutputIncomplete: true}, nil
		}, "/bin/opencode", []string{"auth", "export"}, nil, "/", nil, "auth export")
		if err == nil || !strings.Contains(err.Error(), "incomplete or too large") {
			t.Fatalf("err = %v, want incomplete output error", err)
		}
	})
	t.Run("pre-canceled context is preserved before spawn", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		called := false
		_, err := runOpenCodeCommand(ctx, func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			called = true
			return tools.CmdResult{}, nil
		}, "/bin/opencode", []string{"auth", "export"}, nil, "/", nil, "auth export")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want errors.Is context.Canceled", err)
		}
		if called {
			t.Errorf("process ran with pre-canceled context")
		}
	})
	t.Run("runner error without typed cause keeps context cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started := make(chan struct{})
		go func() {
			<-started
			cancel()
		}()
		secret := []byte(testOpenCodeAccessSecret)
		_, err := runOpenCodeCommand(ctx, func(runCtx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
			close(started)
			<-runCtx.Done()
			return tools.CmdResult{Stdout: secret, Stderr: []byte(testOpenCodeRefreshSecret)},
				errors.New("injected runner diagnostic " + testOpenCodeAccessSecret)
		}, "/bin/opencode", []string{"auth", "export"}, nil, "/", nil, "auth export")
		if err == nil || !strings.Contains(err.Error(), "did not complete") {
			t.Fatalf("err = %v, want runner failure", err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want errors.Is context.Canceled from context state", err)
		}
		requireZeroed(t, "canceled runner stdout", secret)
		if strings.Contains(err.Error(), testOpenCodeAccessSecret) || strings.Contains(err.Error(), "injected runner diagnostic") {
			t.Errorf("runner error contains raw output or arbitrary diagnostic: %v", err)
		}
	})
	t.Run("unknown runner error is scrubbed but GroupKillError is preserved", func(t *testing.T) {
		stdout := []byte(testOpenCodeAccessSecret)
		stderr := []byte(testOpenCodeRefreshSecret)
		runnerErr := errors.Join(
			errors.New("injected runner diagnostic "+testOpenCodeAccessSecret),
			&tools.GroupKillError{Err: errors.New("test group kill failure")},
		)
		_, err := runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			return tools.CmdResult{Stdout: stdout, Stderr: stderr}, runnerErr
		}, "/bin/opencode", []string{"auth", "export"}, nil, "/", nil, "auth export")
		var killErr *tools.GroupKillError
		if !errors.As(err, &killErr) {
			t.Fatalf("err = %v, want errors.As *tools.GroupKillError", err)
		}
		for _, raw := range []string{testOpenCodeAccessSecret, testOpenCodeRefreshSecret, "injected runner diagnostic"} {
			if strings.Contains(err.Error(), raw) {
				t.Errorf("error %q contains raw runner diagnostic %q", err, raw)
			}
		}
		requireZeroed(t, "group-kill stdout", stdout)
		requireZeroed(t, "group-kill stderr", stderr)
	})
	t.Run("runner deadline and group kill identity are preserved", func(t *testing.T) {
		stdout := []byte(testOpenCodeAccessSecret)
		stderr := []byte(testOpenCodeRefreshSecret)
		runnerErr := errors.Join(
			context.DeadlineExceeded,
			errors.New("injected runner diagnostic "+testOpenCodeAccessSecret),
			&tools.GroupKillError{Err: errors.New("test group kill failure")},
		)
		_, err := runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			return tools.CmdResult{Stdout: stdout, Stderr: stderr}, runnerErr
		}, "/bin/opencode", []string{"auth", "export"}, nil, "/", nil, "auth export")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want errors.Is context.DeadlineExceeded", err)
		}
		var killErr *tools.GroupKillError
		if !errors.As(err, &killErr) {
			t.Errorf("err = %v, want errors.As *tools.GroupKillError", err)
		}
		requireZeroed(t, "runner-error stdout", stdout)
		requireZeroed(t, "runner-error stderr", stderr)
		for _, secret := range []string{testOpenCodeAccessSecret, testOpenCodeRefreshSecret} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("runner error contains raw auth output")
			}
		}
	})
}
