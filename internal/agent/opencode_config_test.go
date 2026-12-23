package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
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
      "expires": 4102444800000,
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
  {"id":"cred_opencode_suprema","integrationID":"opencode","label":"Suprema","active":false,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800000}},
  {"id":"cred_openai_default","integrationID":"openai","label":"default","active":true,"value":{"type":"oauth","methodID":"oauth","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800000}},
  {"id":"cred_zai_default","integrationID":"zai-coding-plan","label":"default","active":true,"value":{"type":"key","key":"` + testOpenCodePlanKeySecret + `"}},
  {"id":"cred_opencode_default","integrationID":"opencode","label":"Default","active":true,"value":{"type":"oauth","methodID":"device","refresh":"` + testOpenCodeRefreshSecret + `","access":"` + testOpenCodeAccessSecret + `","expires":4102444800000}}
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
			reapGroup: c.Lifetime == tools.ReapGroup,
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
		// The private session gets the login but nothing that could renew it.
		checkNoSecrets(t, "scoped export", string(out), testOpenCodeOtherKeySecret, testOpenCodeRefreshSecret)
		if !bytes.Contains(entries[0]["value"], []byte(testOpenCodeAccessSecret)) || !bytes.Contains(entries[0]["value"], []byte(`"refresh":"not-copied"`)) {
			t.Error("the scoped login lost its access token or its refresh marker")
		}
	})

	t.Run("refuses a login that is about to expire", func(t *testing.T) {
		payload := func(left time.Duration) []byte {
			return fmt.Appendf(nil, `[{"id":"c","integrationID":"anthropic","label":"x","active":true,"value":{"type":"oauth","methodID":"m","refresh":"malformed-secret-never-leak","access":"malformed-secret-never-leak","expires":%d}}]`, time.Now().Add(left).UnixMilli())
		}
		if _, _, err := scopeOpenCodeAuthExport(payload(openCodeLoginLeft-time.Minute), "anthropic", nil); !errors.Is(err, errOpenCodeLoginExpires) {
			t.Fatalf("expiring login: %v", err)
		}
		if _, _, err := scopeOpenCodeAuthExport(payload(openCodeLoginLeft+time.Minute), "anthropic", nil); err != nil {
			t.Fatalf("lasting login: %v", err)
		}
		// Without a chosen provider the login may never be used, so it doesn't stop the session.
		if _, _, err := scopeOpenCodeAuthExport(payload(0), "", nil); err != nil {
			t.Fatalf("unscoped session: %v", err)
		}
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
		}, []string{"/bin/opencode"}, []string{"auth", "import"}, nil, "/", make([]byte, openCodeAuthMaxBytes+1), "auth import")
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
		}, []string{"/bin/opencode"}, []string{"auth", "export"}, nil, "/", nil, "auth export")
		if err == nil || !strings.Contains(err.Error(), "incomplete or too large") {
			t.Fatalf("err = %v, want output bound error", err)
		}
		requireZeroed(t, "dropped stdout", secret)
	})
	t.Run("output incomplete rejected", func(t *testing.T) {
		_, err := runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
			return tools.CmdResult{OutputIncomplete: true}, nil
		}, []string{"/bin/opencode"}, []string{"auth", "export"}, nil, "/", nil, "auth export")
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
		}, []string{"/bin/opencode"}, []string{"auth", "export"}, nil, "/", nil, "auth export")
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
		}, []string{"/bin/opencode"}, []string{"auth", "export"}, nil, "/", nil, "auth export")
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
		}, []string{"/bin/opencode"}, []string{"auth", "export"}, nil, "/", nil, "auth export")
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
		}, []string{"/bin/opencode"}, []string{"auth", "export"}, nil, "/", nil, "auth export")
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

func TestRunOpenCodeCommandKeepsCommandPrefix(t *testing.T) {
	// A Windows npm shim resolves to node.exe plus its script; every metadata command must keep
	// that prefix ahead of its own arguments and never go through a shell.
	prefix := []string{`C:\node\node.exe`, `C:\npm\node_modules\opencode\bin\opencode`}
	var got []string
	_, err := runOpenCodeCommand(context.Background(), func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
		got = append([]string(nil), c.Argv...)
		return tools.CmdResult{Stdout: []byte("2.5.0\n")}, nil
	}, prefix, []string{"--version"}, nil, "/", nil, "version check")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{prefix[0], prefix[1], "--version"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv = %q, want %q", got, want)
	}
	if len(prefix) != 2 || prefix[1] != `C:\npm\node_modules\opencode\bin\opencode` {
		t.Fatalf("runOpenCodeCommand changed the caller's prefix: %q", prefix)
	}

	called := false
	_, err = runOpenCodeCommand(context.Background(), func(context.Context, tools.Cmd) (tools.CmdResult, error) {
		called = true
		return tools.CmdResult{}, nil
	}, nil, []string{"--version"}, nil, "/", nil, "version check")
	if err == nil || called {
		t.Fatalf("empty prefix: err = %v, ran = %v; want refusal before spawn", err, called)
	}
}
