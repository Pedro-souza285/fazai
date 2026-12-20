package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func writeCatalogCLI(t *testing.T, name, stdout, stderr string, exit int) (exe, record string) {
	t.Helper()
	dir := t.TempDir()
	exe = filepath.Join(dir, name)
	record = filepath.Join(dir, "record")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("{\n")
	b.WriteString("  printf '=== call ===\\n'\n")
	b.WriteString("  printf 'pwd=%s\\n' \"$PWD\"\n")
	b.WriteString("  printf 'args=%s\\n' \"$*\"\n")
	b.WriteString("  env\n")
	b.WriteString("} >> " + shellQuote(record) + "\n")
	if stdout != "" {
		b.WriteString("cat <<'FAZAI_CATALOG_EOF'\n")
		b.WriteString(strings.TrimSuffix(stdout, "\n"))
		b.WriteString("\nFAZAI_CATALOG_EOF\n")
	}
	if stderr != "" {
		b.WriteString("printf '%s\\n' " + shellQuote(stderr) + " >&2\n")
	}
	b.WriteString("exit " + strconv.Itoa(exit) + "\n")
	if err := os.WriteFile(exe, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, record
}

// writeOpenCodeCLI fakes the two catalog invocations: --version and models --standalone.
// Every call appends a record block with its cwd, args, environment and the isolated config body.
func writeOpenCodeCLI(t *testing.T, versionOut, modelsOut, stderr string, modelsExit int) (exe, record string) {
	t.Helper()
	dir := t.TempDir()
	exe = filepath.Join(dir, "opencode")
	record = filepath.Join(dir, "record")
	versionFile := filepath.Join(dir, "version.out")
	modelsFile := filepath.Join(dir, "models.out")
	if err := os.WriteFile(versionFile, []byte(versionOut), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelsFile, []byte(modelsOut), 0o600); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("{\n")
	b.WriteString("  printf '=== call ===\\n'\n")
	b.WriteString("  printf 'pwd=%s\\n' \"$PWD\"\n")
	b.WriteString("  printf 'args=%s\\n' \"$*\"\n")
	b.WriteString("  env\n")
	b.WriteString("  printf 'config-begin\\n'\n")
	b.WriteString("  cfg=\"${OPENCODE_CONFIG:-$OPENCODE_CONFIG_DIR/opencode.json}\"\n")
	b.WriteString("  if [ -n \"$cfg\" ] && [ -f \"$cfg\" ]; then cat \"$cfg\"; fi\n")
	b.WriteString("  printf '\\nconfig-end\\n'\n")
	b.WriteString("} >> " + shellQuote(record) + "\n")
	b.WriteString("case \"$1\" in\n")
	b.WriteString("  --version)\n")
	b.WriteString("    cat " + shellQuote(versionFile) + "\n")
	b.WriteString("    exit 0\n")
	b.WriteString("    ;;\n")
	b.WriteString("  models)\n")
	b.WriteString("    cat " + shellQuote(modelsFile) + "\n")
	if stderr != "" {
		b.WriteString("    printf '%s\\n' " + shellQuote(stderr) + " >&2\n")
	}
	b.WriteString("    exit " + strconv.Itoa(modelsExit) + "\n")
	b.WriteString("    ;;\n")
	b.WriteString("  *)\n")
	b.WriteString("    exit 99\n")
	b.WriteString("    ;;\n")
	b.WriteString("esac\n")
	if err := os.WriteFile(exe, []byte(b.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, record
}

type catalogRecord struct {
	pwd    string
	args   string
	env    map[string]string
	config string
}

func readCatalogRecords(t *testing.T, path string) []catalogRecord {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []catalogRecord
	var cur *catalogRecord
	var cfg strings.Builder
	inConfig := false
	flush := func() {
		if cur == nil {
			return
		}
		cur.config = strings.TrimSuffix(cfg.String(), "\n")
		out = append(out, *cur)
		cur = nil
		cfg.Reset()
		inConfig = false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if line == "=== call ===" {
			flush()
			cur = &catalogRecord{env: map[string]string{}}
			continue
		}
		if cur == nil {
			continue
		}
		if line == "config-begin" {
			inConfig = true
			continue
		}
		if inConfig && line == "config-end" {
			inConfig = false
			continue
		}
		if inConfig {
			cfg.WriteString(line)
			cfg.WriteByte('\n')
			continue
		}
		if v, ok := strings.CutPrefix(line, "pwd="); ok {
			cur.pwd = v
			continue
		}
		if v, ok := strings.CutPrefix(line, "args="); ok {
			cur.args = v
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			cur.env[k] = v
		}
	}
	flush()
	return out
}

func readCatalogRecord(t *testing.T, path string) catalogRecord {
	t.Helper()
	recs := readCatalogRecords(t, path)
	if len(recs) != 1 {
		t.Fatalf("recorded %d invocations, want 1", len(recs))
	}
	return recs[0]
}

func catalogFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "models", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hostileCatalogEnv(t *testing.T) []string {
	t.Helper()
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"XDG_RUNTIME_DIR=" + testMemoryRoot(t),
		"XDG_CONFIG_HOME=" + t.TempDir(),
		"XDG_CACHE_HOME=" + t.TempDir(),
		"XDG_STATE_HOME=" + t.TempDir(),
		"TMPDIR=" + t.TempDir(),
		"LANG=C",
		"OPENAI_API_KEY=sk-openai-test-secret",
		"ANTHROPIC_API_KEY=sk-ant-test-secret",
		"ANTHROPIC_AUTH_TOKEN=auth-token-test-secret",
		"CLAUDE_CODE_OAUTH_TOKEN=claude-oauth-test-secret",
		"CLAUDE_CONFIG_DIR=" + t.TempDir(),
		"AWS_SECRET_ACCESS_KEY=aws-test-secret",
		"GITHUB_TOKEN=github-test-secret",
		"HTTPS_PROXY=http://user:proxy-password@proxy.example:8080",
		"OPENCODE_API_KEY=opencode-api-test-secret",
		"KIMI_API_KEY=kimi-api-test-secret",
		"ZHIPU_API_KEY=zhipu-api-test-secret",
		"OPENCODE_CONFIG=" + filepath.Join(t.TempDir(), "evil.json"),
		"OPENCODE_CONFIG_CONTENT={\"policies\":[]}",
		"OPENCODE_CONFIG_DIR=" + t.TempDir(),
		"OPENCODE_CONFIG_PROJECT_DISABLE=0",
		"OPENCODE_DISABLE_PROJECT_CONFIG=0",
		"OPENCODE_DISABLE_AUTOUPDATE=0",
		"OPENCODE_DISABLE_CLAUDE_CODE=0",
		"OPENCODE_MODELS_URL=http://models.invalid/api.json",
		"CODEX_HOME=" + t.TempDir(),
		"CODEX_SQLITE_HOME=" + t.TempDir(),
	}
}

func catalogTestDeps(t *testing.T) catalogDeps {
	t.Helper()
	return catalogDeps{
		env:            hostileCatalogEnv(t),
		commandTimeout: 2 * time.Second,
		httpTimeout:    2 * time.Second,
		maxCommand:     1 << 20,
		maxMetadata:    1 << 20,
	}
}

func assertCatalogEnvSafe(t *testing.T, env map[string]string) {
	t.Helper()
	for _, key := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
		"CLAUDE_CONFIG_DIR", "AWS_SECRET_ACCESS_KEY", "GITHUB_TOKEN",
		"OPENCODE_API_KEY", "KIMI_API_KEY", "ZHIPU_API_KEY", "OPENCODE_CONFIG_CONTENT", "OPENCODE_MODELS_URL",
	} {
		if v, ok := env[key]; ok {
			t.Errorf("%s reached catalog CLI: %q", key, v)
		}
	}
	if env["PATH"] == "" || env["HOME"] == "" {
		t.Errorf("PATH/HOME missing from catalog environment: %v", env)
	}
}

func assertPrivateDirRemoved(t *testing.T, dir string) {
	t.Helper()
	if dir == "" {
		t.Fatal("fake CLI did not record its working directory")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("private catalog cwd survived: stat error %v", err)
	}
}

func assertPrivateRootRemoved(t *testing.T, rec catalogRecord) {
	t.Helper()
	home := rec.env["HOME"]
	if home == "" {
		t.Fatal("fake CLI did not record HOME")
	}
	root := filepath.Dir(home)
	if root == "" || root == "." || root == string(filepath.Separator) {
		t.Fatalf("unexpected private root for HOME %q", home)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("private catalog root survived: stat error %v", err)
	}
}

func assertOpenCodeCatalogConfig(t *testing.T, raw string) {
	t.Helper()
	var got any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("isolated OpenCode config is not valid JSON: %v\n%s", err, raw)
	}
	want := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"update":  "disable",
		"policies": []any{
			map[string]any{"action": "tool.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "plugin.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "skill.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "mcp.use", "resource": "*", "effect": "deny"},
			map[string]any{"action": "websearch.use", "resource": "*", "effect": "deny"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("isolated OpenCode config = %#v, want %#v", got, want)
	}
	for _, absent := range []string{`"integration.use"`, `"integration.connect"`} {
		if strings.Contains(raw, absent) {
			t.Errorf("isolated OpenCode config must not deny %s wildcard: %s", absent, raw)
		}
	}
}

func assertOpenCodeEnv(t *testing.T, rec catalogRecord, sourceDB string) {
	t.Helper()
	assertCatalogEnvSafe(t, rec.env)
	root := filepath.Dir(rec.env["HOME"])
	if !filepath.IsAbs(root) || root == string(filepath.Separator) {
		t.Fatalf("HOME %q is not under a private root", rec.env["HOME"])
	}
	for _, key := range []string{
		"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME",
		"XDG_RUNTIME_DIR", "TMPDIR", "OPENCODE_CONFIG_DIR", "OPENCODE_CONFIG",
	} {
		v := rec.env[key]
		if v == "" || (v != root && !strings.HasPrefix(v, root+string(filepath.Separator))) {
			t.Errorf("%s = %q is not under the private root %q", key, v, root)
		}
	}
	if rec.pwd == "" || (rec.pwd != root && !strings.HasPrefix(rec.pwd, root+string(filepath.Separator))) {
		t.Errorf("cwd = %q is not under the private root %q", rec.pwd, root)
	}
	configDir := rec.env["OPENCODE_CONFIG_DIR"]
	configFile := filepath.Join(configDir, "opencode.json")
	if rec.env["OPENCODE_CONFIG"] != configFile {
		t.Errorf("OPENCODE_CONFIG = %q, want %q", rec.env["OPENCODE_CONFIG"], configFile)
	}
	if rec.pwd == configDir {
		t.Errorf("cwd must be a separate empty directory, not the config dir %q", configDir)
	}
	if rec.env["XDG_CONFIG_HOME"] == configDir {
		t.Errorf("XDG_CONFIG_HOME must not be the explicit config dir %q", configDir)
	}
	if rec.env["OPENCODE_DISABLE_PROJECT_CONFIG"] != "1" {
		t.Errorf("OPENCODE_DISABLE_PROJECT_CONFIG = %q, want 1", rec.env["OPENCODE_DISABLE_PROJECT_CONFIG"])
	}
	if rec.env["OPENCODE_CONFIG_PROJECT_DISABLE"] != "1" {
		t.Errorf("OPENCODE_CONFIG_PROJECT_DISABLE = %q, want 1", rec.env["OPENCODE_CONFIG_PROJECT_DISABLE"])
	}
	if rec.env["OPENCODE_DISABLE_CLAUDE_CODE"] != "1" {
		t.Errorf("OPENCODE_DISABLE_CLAUDE_CODE = %q, want 1", rec.env["OPENCODE_DISABLE_CLAUDE_CODE"])
	}
	if rec.env["OPENCODE_DISABLE_AUTOUPDATE"] != "1" {
		t.Errorf("OPENCODE_DISABLE_AUTOUPDATE = %q, want 1", rec.env["OPENCODE_DISABLE_AUTOUPDATE"])
	}
	if rec.env["NO_COLOR"] != "1" {
		t.Errorf("NO_COLOR = %q, want 1", rec.env["NO_COLOR"])
	}
	wantDB := sourceDB
	if wantDB == "" {
		wantDB = filepath.Join(rec.env["XDG_DATA_HOME"], "opencode", "opencode.db")
		if !strings.HasPrefix(wantDB, root+string(filepath.Separator)) {
			t.Errorf("private OPENCODE_DB %q is not under the private root %q", wantDB, root)
		}
	}
	if rec.env["OPENCODE_DB"] != wantDB {
		t.Errorf("OPENCODE_DB = %q, want %q", rec.env["OPENCODE_DB"], wantDB)
	}
	for _, key := range []string{
		"OPENCODE_CONFIG_CONTENT", "CODEX_HOME", "CODEX_SQLITE_HOME",
		"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER",
	} {
		if v, ok := rec.env[key]; ok {
			t.Errorf("%s inherited from caller: %q", key, v)
		}
	}
	assertOpenCodeCatalogConfig(t, rec.config)
}

func withEnv(env []string, kv ...string) []string {
	return append(append([]string(nil), env...), kv...)
}

type catalogDoerFunc func(*http.Request) (*http.Response, error)

func (f catalogDoerFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func catalogHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func catalogTimeoutDoer() catalogHTTPDoer {
	return catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})
}

type catalogBlockingBody struct {
	ctx  context.Context
	data string
	fail bool
	off  int
}

func (b *catalogBlockingBody) Read(p []byte) (int, error) {
	<-b.ctx.Done()
	if b.fail {
		return 0, b.ctx.Err()
	}
	if b.off >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.off:])
	b.off += n
	return n, nil
}

func (b *catalogBlockingBody) Close() error { return nil }

type catalogErrorBody struct{ err error }

func (b catalogErrorBody) Read([]byte) (int, error) { return 0, b.err }
func (b catalogErrorBody) Close() error             { return nil }

type catalogTrackingBody struct{ closed atomic.Bool }

func (b *catalogTrackingBody) Read([]byte) (int, error) { return 0, errors.New("unread body") }
func (b *catalogTrackingBody) Close() error {
	b.closed.Store(true)
	return nil
}

type scriptedCancelContext struct {
	done        chan struct{}
	nilErrCalls int32
	calls       atomic.Int32
	closed      atomic.Bool
}

func newScriptedCancelContext(nilErrCalls int32) *scriptedCancelContext {
	return &scriptedCancelContext{done: make(chan struct{}), nilErrCalls: nilErrCalls}
}

func (c *scriptedCancelContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *scriptedCancelContext) Done() <-chan struct{}       { return c.done }
func (c *scriptedCancelContext) Value(any) any               { return nil }

func (c *scriptedCancelContext) Err() error {
	if c.closed.Load() {
		return context.Canceled
	}
	if c.calls.Add(1) <= c.nilErrCalls {
		return nil
	}
	if c.closed.CompareAndSwap(false, true) {
		close(c.done)
	}
	return context.Canceled
}

func catalogResponseWithBody(status int, body io.ReadCloser) *http.Response {
	resp := catalogHTTPResponse(status, "")
	resp.Body = body
	return resp
}

const openCodeVisionModelJSON = `{"id":"vision","type":"chat","name":"Provider A Vision","release_date":"2026-01-01","modalities":{"input":["text","image/png"],"output":["text"]},"api":{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}},"recommended_api":"responses"}`

const openCodeMetadataOneVision = `{"providera":{"id":"providera","name":"Provider A","env":[],"models":{"vision":` + openCodeVisionModelJSON + `}}}`

func metadataFastDeps(t *testing.T, doer catalogHTTPDoer) catalogDeps {
	t.Helper()
	deps := catalogTestDeps(t)
	deps.httpDoer = doer
	deps.httpTimeout = 30 * time.Millisecond
	return deps
}

func TestListModelsClaudeAliases(t *testing.T) {
	want := []core.ModelInfo{
		{ID: "opus", Name: "Opus"},
		{ID: "sonnet", Name: "Sonnet"},
		{ID: "haiku", Name: "Haiku"},
		{ID: "fable", Name: "Fable"},
	}
	for _, kind := range []core.AgentKind{"", core.AgentClaude} {
		got, err := ListModels(context.Background(), kind)
		if err != nil {
			t.Fatalf("ListModels(%q): %v", kind, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ListModels(%q) = %#v, want %#v", kind, got, want)
		}
	}
}

func TestListModelsUnknownKind(t *testing.T) {
	_, err := ListModels(context.Background(), core.AgentKind("unknown\x00kind"))
	if err == nil {
		t.Fatal("unknown kind succeeded")
	}
	if !strings.Contains(err.Error(), "unknown agent kind") {
		t.Fatalf("error = %q", err)
	}
	if strings.ContainsRune(err.Error(), '\x00') {
		t.Errorf("error contains a raw control character: %q", err)
	}
}

func TestListModelsCodexDispatchFilters(t *testing.T) {
	exe, recPath := writeCatalogCLI(t, "codex", catalogFixture(t, "codex-catalog.json"), "", 0)
	deps := catalogTestDeps(t)
	deps.codexExe = exe
	got, err := listModels(context.Background(), core.AgentCodex, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := []core.ModelInfo{
		{ID: "gpt-vision-first", Name: "GPT Vision First"},
		{ID: "gpt-vision-noname", Name: "gpt-vision-noname"},
		{ID: "gpt-vision-middle", Name: "GPT Vision Middle"},
		{ID: "gpt-vision-late", Name: "GPT Vision Late", Default: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}

	rec := readCatalogRecord(t, recPath)
	if rec.args != "debug models --bundled" {
		t.Errorf("args = %q", rec.args)
	}
	assertCatalogEnvSafe(t, rec.env)
	root := filepath.Dir(rec.env["HOME"])
	if !filepath.IsAbs(root) || root == string(filepath.Separator) {
		t.Fatalf("HOME %q is not under a private root", rec.env["HOME"])
	}
	for _, key := range []string{
		"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
		"XDG_RUNTIME_DIR", "TMPDIR", "CODEX_HOME", "CODEX_SQLITE_HOME",
	} {
		v := rec.env[key]
		if v == "" || (v != root && !strings.HasPrefix(v, root+string(filepath.Separator))) {
			t.Errorf("%s = %q is not under the private root %q", key, v, root)
		}
	}
	if rec.env["CODEX_SQLITE_HOME"] != rec.env["CODEX_HOME"] {
		t.Errorf("CODEX_SQLITE_HOME = %q, want CODEX_HOME %q", rec.env["CODEX_SQLITE_HOME"], rec.env["CODEX_HOME"])
	}
	if rec.env["NO_COLOR"] != "1" {
		t.Errorf("NO_COLOR = %q, want 1", rec.env["NO_COLOR"])
	}
	for _, key := range []string{
		"OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR", "OPENCODE_DB",
		"OPENCODE_DISABLE_PROJECT_CONFIG", "OPENCODE_CONFIG_PROJECT_DISABLE",
		"CLAUDE_CONFIG_DIR", "CLAUDE_CODE_OAUTH_TOKEN", "MCP_TOOL_TIMEOUT", "DISABLE_AUTOUPDATER",
	} {
		if v, ok := rec.env[key]; ok {
			t.Errorf("%s leaked into Codex catalog environment: %q", key, v)
		}
	}
	assertPrivateDirRemoved(t, rec.pwd)
	assertPrivateRootRemoved(t, rec)
}

func TestListModelsCodexMalformedOutputDoesNotLeakInput(t *testing.T) {
	secret := "sk-malformed-test-secret"
	blob := strings.Repeat("a", 96)
	exe, _ := writeCatalogCLI(t, "codex", "not json api_key="+secret+" "+blob, "", 0)
	deps := catalogTestDeps(t)
	deps.codexExe = exe
	_, err := listModels(context.Background(), core.AgentCodex, deps)
	if err == nil {
		t.Fatal("malformed catalog succeeded")
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), blob) {
		t.Errorf("error leaks malformed catalog input: %q", err)
	}
}

func TestListModelsCodexMissingCLI(t *testing.T) {
	deps := catalogTestDeps(t)
	deps.codexExe = filepath.Join(t.TempDir(), "missing-codex")
	_, err := listModels(context.Background(), core.AgentCodex, deps)
	if err == nil {
		t.Fatal("missing Codex CLI succeeded")
	}
	if !strings.Contains(err.Error(), "codex model catalog") {
		t.Fatalf("error = %q", err)
	}
}

func writeExecSleepCLI(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestListModelsCodexTimeoutStopsProcess(t *testing.T) {
	exe := writeExecSleepCLI(t, "codex")
	deps := catalogTestDeps(t)
	deps.codexExe = exe
	deps.commandTimeout = 250 * time.Millisecond
	start := time.Now()
	_, err := listModels(context.Background(), core.AgentCodex, deps)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error = %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout error does not wrap DeadlineExceeded: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("timeout took %s", elapsed)
	}
}

func TestListModelsCodexParentCancelStopsProcess(t *testing.T) {
	exe := writeExecSleepCLI(t, "codex")
	deps := catalogTestDeps(t)
	deps.codexExe = exe
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(50*time.Millisecond, cancel)
	defer timer.Stop()
	start := time.Now()
	_, err := listModels(ctx, core.AgentCodex, deps)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("cancellation took %s", elapsed)
	}
}

func TestListModelsCodexOutputLimit(t *testing.T) {
	exe, _ := writeCatalogCLI(t, "codex", catalogFixture(t, "codex-catalog.json"), "", 0)
	deps := catalogTestDeps(t)
	deps.codexExe = exe
	deps.maxCommand = 128
	_, err := listModels(context.Background(), core.AgentCodex, deps)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("output-limit error = %v", err)
	}
}

func TestListModelsCodexIncompleteStdoutRejected(t *testing.T) {
	exe, _ := writeCatalogCLI(t, "codex", catalogFixture(t, "codex-catalog.json"), "", 0)
	for _, tc := range []struct {
		name string
		res  tools.CmdResult
	}{
		{name: "output incomplete", res: tools.CmdResult{Stdout: []byte(catalogFixture(t, "codex-catalog.json")), OutputIncomplete: true}},
		{name: "stdout dropped", res: tools.CmdResult{Stdout: []byte(catalogFixture(t, "codex-catalog.json")), StdoutDropped: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got tools.Cmd
			deps := catalogTestDeps(t)
			deps.codexExe = exe
			deps.runProcess = func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
				got = c
				return tc.res, nil
			}
			_, err := listModels(context.Background(), core.AgentCodex, deps)
			if err == nil || !strings.Contains(err.Error(), "incomplete or too large") {
				t.Fatalf("error = %v, want incomplete output rejection", err)
			}
			if !got.ReapGroup || got.MaxOutput != deps.maxCommand {
				t.Errorf("shared runner options = ReapGroup %v MaxOutput %d, want true and %d", got.ReapGroup, got.MaxOutput, deps.maxCommand)
			}
			if !reflect.DeepEqual(got.Argv, []string{exe, "debug", "models", "--bundled"}) {
				t.Errorf("argv = %#v", got.Argv)
			}
			if !filepath.IsAbs(got.Dir) || !strings.Contains(got.Dir, catalogMemoryPrefix) {
				t.Errorf("private command dir = %q, want memory-backed catalog dir", got.Dir)
			}
			if len(got.Env) == 0 {
				t.Error("command env is empty")
			}
		})
	}
}

func TestListModelsCodexPropagatesGroupKillError(t *testing.T) {
	exe, _ := writeCatalogCLI(t, "codex", catalogFixture(t, "codex-catalog.json"), "", 0)
	killErr := &tools.GroupKillError{Err: errors.New("operation not permitted")}

	t.Run("parent cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		deps := catalogTestDeps(t)
		deps.codexExe = exe
		deps.runProcess = func(cctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
			cancel()
			<-cctx.Done()
			return tools.CmdResult{}, errors.Join(cctx.Err(), killErr)
		}
		_, err := listModels(ctx, core.AgentCodex, deps)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error does not wrap context.Canceled: %v", err)
		}
		var ke *tools.GroupKillError
		if !errors.As(err, &ke) || ke != killErr {
			t.Errorf("error does not preserve GroupKillError: %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		deps := catalogTestDeps(t)
		deps.codexExe = exe
		deps.commandTimeout = 30 * time.Millisecond
		deps.runProcess = func(cctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
			<-cctx.Done()
			return tools.CmdResult{}, errors.Join(cctx.Err(), killErr)
		}
		_, err := listModels(context.Background(), core.AgentCodex, deps)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("timeout error = %v", err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error does not wrap DeadlineExceeded: %v", err)
		}
		var ke *tools.GroupKillError
		if !errors.As(err, &ke) || ke != killErr {
			t.Errorf("error does not preserve GroupKillError: %v", err)
		}
	})
}

func TestListModelsCodexStderrIsSanitized(t *testing.T) {
	secret := "sk-stderr-test-secret"
	blob := strings.Repeat("x", 96)
	proxy := "http://user:proxy-password@proxy.example:8080"
	exe, _ := writeCatalogCLI(t, "codex", "", "failed api_key="+secret+" proxy="+proxy+" blob="+blob, 42)
	deps := catalogTestDeps(t)
	deps.codexExe = exe
	_, err := listModels(context.Background(), core.AgentCodex, deps)
	if err == nil {
		t.Fatal("failing CLI succeeded")
	}
	for _, leaked := range []string{secret, blob, "proxy-password"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("error leaks %q: %q", leaked, err)
		}
	}
	if len([]rune(err.Error())) > 500 {
		t.Errorf("error is not bounded and sanitized: %q", err)
	}
}

func opencodeTestOutput() string {
	return strings.Join([]string{
		"providera/vision",
		"providera/text",
		"providera/attach",
		"providera/cap-object",
		"providera/fallback",
		"providera/messages",
		"providera/interactions",
		"providera/ambiguous-cloudflare",
		"providera/malformed-fields-alternate",
		"providera/mime",
		"providera/group/model",
		"providera/recommended-after-chat",
		"providera/recommended-chat",
		"providera/recommended-unknown",
		"providera/route-modalities-text",
		"providera/malformed-alternate",
		"providera/mismatched-sdk",
		"providera/unknown-protocol",
		"providera/unproven-aisdk",
		"providera/malformed-sdk",
		"providera/malformed-route",
		"providera/missing-sdk",
		"providera/nonchat",
		"providera/unknown",
		"opencode-go/kimi-k3.1-pro",
		"opencode-go/muse-ember-1.1",
		"other/vision",
		"missing/vision",
		"providera/vision",
	}, "\n") + "\n"
}

func TestListModelsOpenCodeDispatchIntersectsMetadata(t *testing.T) {
	exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", opencodeTestOutput(), "", 0)
	metadata := catalogFixture(t, "models-dev.json")
	var gotAuth, gotCookie, gotUA, gotURL atomic.Value
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		gotAuth.Store(req.Header.Get("Authorization"))
		gotCookie.Store(req.Header.Get("Cookie"))
		gotUA.Store(req.Header.Get("User-Agent"))
		gotURL.Store(req.URL.String())
		return catalogHTTPResponse(http.StatusOK, metadata), nil
	})

	got, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := []core.ModelInfo{
		{ID: "opencode-go/muse-ember-1.1", Name: "Muse Ember 1.1"},
		{ID: "other/vision", Name: "Other Vision"},
		{ID: "providera/fallback", Name: "Provider A Fallback"},
		{ID: "providera/group/model", Name: "Provider A Nested Model"},
		{ID: "providera/interactions", Name: "Provider A Interactions"},
		{ID: "providera/messages", Name: "Provider A Messages"},
		{ID: "providera/mime", Name: "Provider A MIME Image"},
		{ID: "providera/recommended-after-chat", Name: "Provider A Recommended After Chat"},
		{ID: "providera/vision", Name: "Provider A Vision"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
	if gotAuth.Load() != "" || gotCookie.Load() != "" {
		t.Errorf("metadata request carried credentials: auth=%q cookie=%q", gotAuth.Load(), gotCookie.Load())
	}
	if gotUA.Load() != "fazai" {
		t.Errorf("metadata user agent = %q", gotUA.Load())
	}
	if url, _ := gotURL.Load().(string); url != modelsDevAPIURL {
		t.Errorf("metadata URL = %q, want fixed public catalog %q", url, modelsDevAPIURL)
	}

	recs := readCatalogRecords(t, recPath)
	if len(recs) != 2 {
		t.Fatalf("recorded %d OpenCode invocations, want 2", len(recs))
	}
	if recs[0].args != "--version" {
		t.Errorf("first invocation args = %q, want --version", recs[0].args)
	}
	if recs[1].args != "models --standalone --log-level none" {
		t.Errorf("second invocation args = %q, want models --standalone --log-level none", recs[1].args)
	}
	for i, rec := range recs {
		if i > 0 && rec.pwd != recs[0].pwd {
			t.Errorf("invocation %d cwd = %q, want same private root as first %q", i, rec.pwd, recs[0].pwd)
		}
		assertOpenCodeEnv(t, rec, "")
	}
	assertPrivateRootRemoved(t, recs[0])
}

func TestListModelsOpenCodeSourceDBOverride(t *testing.T) {
	for _, tc := range []struct {
		name       string
		useDataDir bool
	}{
		{name: "default HOME data dir"},
		{name: "explicit XDG_DATA_HOME", useDataDir: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
			var calls atomic.Int32
			deps := catalogTestDeps(t)
			deps.metadataURL = "https://models.dev.test/api.json"
			deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return catalogHTTPResponse(http.StatusOK, catalogFixture(t, "models-dev.json")), nil
			})
			sourceBase := filepath.Join(t.TempDir(), "source")
			sourceDB := filepath.Join(sourceBase, "opencode", "opencode.db")
			if err := os.MkdirAll(filepath.Dir(sourceDB), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sourceDB, []byte("fake login db"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.useDataDir {
				deps.env = withEnv(deps.env, "XDG_DATA_HOME="+sourceBase)
			} else {
				// Point HOME at the tree that holds .local/share/opencode/opencode.db.
				sourceDB = filepath.Join(sourceBase, ".local", "share", "opencode", "opencode.db")
				if err := os.MkdirAll(filepath.Dir(sourceDB), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sourceDB, []byte("fake login db"), 0o600); err != nil {
					t.Fatal(err)
				}
				deps.env = withEnv(deps.env, "HOME="+sourceBase)
			}
			deps.opencodeExe = exe
			got, err := listModels(context.Background(), core.AgentOpenCode, deps)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].ID != "providera/vision" {
				t.Fatalf("models = %#v", got)
			}
			if calls.Load() != 1 {
				t.Errorf("metadata calls = %d, want 1", calls.Load())
			}
			recs := readCatalogRecords(t, recPath)
			if len(recs) != 2 {
				t.Fatalf("recorded %d invocations, want 2", len(recs))
			}
			for _, rec := range recs {
				assertOpenCodeEnv(t, rec, sourceDB)
				if rec.env["XDG_DATA_HOME"] == sourceBase {
					t.Errorf("XDG_DATA_HOME still points at source data dir %q", sourceBase)
				}
			}
			assertPrivateRootRemoved(t, recs[0])
		})
	}
}

func openCodeMetadataDoer(t *testing.T) catalogHTTPDoer {
	t.Helper()
	return catalogDoerFunc(func(*http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, catalogFixture(t, "models-dev.json")), nil
	})
}

func TestOpenCodeMetadataDefaultHTTPTimeout(t *testing.T) {
	if catalogHTTPTimeout <= 0 || catalogHTTPTimeout > 5*time.Second {
		t.Fatalf("catalogHTTPTimeout = %s, want positive and no more than 5s", catalogHTTPTimeout)
	}
	deps := defaultCatalogDeps()
	if deps.httpTimeout != catalogHTTPTimeout {
		t.Errorf("default http timeout = %s, want %s", deps.httpTimeout, catalogHTTPTimeout)
	}
	client, ok := deps.httpDoer.(*http.Client)
	if !ok {
		t.Fatalf("default HTTP doer = %T, want *http.Client", deps.httpDoer)
	}
	if client.Timeout != catalogHTTPTimeout {
		t.Errorf("default HTTP client timeout = %s, want %s", client.Timeout, catalogHTTPTimeout)
	}
}

func TestFetchOpenCodeMetadataUsesFixedPublicGETWithoutUserData(t *testing.T) {
	var gotReq *http.Request
	deps := defaultCatalogDeps()
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		gotReq = req
		return catalogHTTPResponse(http.StatusOK, openCodeMetadataOneVision), nil
	})
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(metadata) != 1 {
		t.Fatalf("metadata providers = %#v", metadata)
	}
	if gotReq == nil {
		t.Fatal("metadata doer did not receive a request")
	}
	if gotReq.Method != http.MethodGet {
		t.Errorf("method = %q, want GET", gotReq.Method)
	}
	if gotReq.URL.String() != modelsDevAPIURL {
		t.Errorf("URL = %q, want fixed public catalog %q", gotReq.URL.String(), modelsDevAPIURL)
	}
	if gotReq.URL.RawQuery != "type=chat,decision,image,video,realtime,embedding,transcription&include=openai-codex,openai-chatgpt" {
		t.Errorf("metadata request query = %q, want fixed v2 catalog query", gotReq.URL.RawQuery)
	}
	if gotReq.Body != nil {
		t.Errorf("metadata GET carried a body")
	}
	for _, key := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		if value := gotReq.Header.Get(key); value != "" {
			t.Errorf("metadata request carried %s: %q", key, value)
		}
	}
	wantHeaders := map[string]string{"Accept": "application/json", "User-Agent": "fazai"}
	if len(gotReq.Header) != len(wantHeaders) {
		t.Errorf("metadata request headers = %#v, want exactly %#v", gotReq.Header, wantHeaders)
	}
	for key, want := range wantHeaders {
		values := gotReq.Header.Values(key)
		if len(values) != 1 || values[0] != want {
			t.Errorf("%s header = %#v, want %q", key, values, want)
		}
	}
}

func TestFetchOpenCodeMetadataTimeout(t *testing.T) {
	deps := metadataFastDeps(t, catalogTimeoutDoer())
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil on timeout", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v, want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Errorf("timeout error = %q, want clear timeout text", err)
	}
}

func TestFetchOpenCodeMetadataClosesResponseWhenDoerReturnsError(t *testing.T) {
	body := &catalogTrackingBody{}
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogResponseWithBody(http.StatusOK, body), errors.New("transport failed")
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after doer error", metadata)
	}
	if err == nil {
		t.Fatal("doer error succeeded")
	}
	if !body.closed.Load() {
		t.Error("response body was not closed when doer returned response plus error")
	}
}

func TestFetchOpenCodeMetadataTransportDeadlineIsTyped(t *testing.T) {
	secret := "transport-secret-userinfo"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("transport private detail %s: %w", secret, context.DeadlineExceeded)
	}))
	deps.httpTimeout = time.Second
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after transport deadline", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("transport-deadline error = %v, want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "request timed out") {
		t.Errorf("transport-deadline error = %q, want clear timeout text", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("transport-deadline error leaks raw diagnostics: %q", err)
	}
	if strings.Contains(err.Error(), "unavailable;") {
		t.Errorf("user-facing error prefix contains a semicolon: %q", err)
	}
}

func TestFetchOpenCodeMetadataBodyDeadlineIsTyped(t *testing.T) {
	secret := "body-secret-token"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := catalogErrorBody{err: fmt.Errorf("body private detail %s: %w", secret, context.DeadlineExceeded)}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	deps.httpTimeout = time.Second
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after body deadline", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("body transport-deadline error = %v, want DeadlineExceeded", err)
	}
	if !strings.Contains(err.Error(), "request timed out") {
		t.Errorf("body transport-deadline error = %q, want clear timeout text", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("body transport-deadline error leaks raw diagnostics: %q", err)
	}
}

func TestFetchOpenCodeMetadataNetworkErrorIsGeneric(t *testing.T) {
	secret := "proxy-userinfo-password"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("proxyconnect to http://user:%s@proxy.invalid using token %s", secret, secret)
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after network failure", metadata)
	}
	if err == nil {
		t.Fatal("network failure succeeded")
	}
	for _, want := range []string{"opencode model metadata unavailable", "image-capable models cannot be verified", "network request failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "proxy.invalid") {
		t.Errorf("network error leaks transport diagnostics: %q", err)
	}
}

func TestFetchOpenCodeMetadataBodyReadErrorIsGeneric(t *testing.T) {
	secret := "sk-body-read-test-secret"
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := catalogErrorBody{err: errors.New("body token " + secret)}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after body failure", metadata)
	}
	if err == nil {
		t.Fatal("body failure succeeded")
	}
	for _, want := range []string{"opencode model metadata unavailable", "image-capable models cannot be verified", "response could not be read"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("body-read error leaks response diagnostics: %q", err)
	}
}

func TestFetchOpenCodeMetadataCancellationHasPriorityOverDeadline(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		cancel()
		return nil, req.Context().Err()
	}))
	metadata, err := fetchOpenCodeMetadata(ctx, deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after cancellation", metadata)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation-priority error = %v, want context.Canceled", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancellation-priority error also reports deadline: %v", err)
	}
}

func TestFetchOpenCodeMetadataLateResponseRejected(t *testing.T) {
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return catalogHTTPResponse(http.StatusOK, openCodeMetadataOneVision), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil for late response", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late-response error = %v, want DeadlineExceeded", err)
	}
}

func TestFetchOpenCodeMetadataBodyReadDeadline(t *testing.T) {
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := &catalogBlockingBody{ctx: req.Context(), fail: true}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil after body deadline", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("body-deadline error = %v, want DeadlineExceeded", err)
	}
}

func TestFetchOpenCodeMetadataLateBodyRejected(t *testing.T) {
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		body := &catalogBlockingBody{ctx: req.Context(), data: openCodeMetadataOneVision}
		return catalogResponseWithBody(http.StatusOK, body), nil
	}))
	metadata, err := fetchOpenCodeMetadata(context.Background(), deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil for late body", metadata)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late-body error = %v, want DeadlineExceeded", err)
	}
}

func TestFetchOpenCodeMetadataCancellationAfterDecodeRejected(t *testing.T) {
	ctx := newScriptedCancelContext(2)
	deps := metadataFastDeps(t, catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, openCodeMetadataOneVision), nil
	}))
	deps.httpTimeout = time.Second
	metadata, err := fetchOpenCodeMetadata(ctx, deps)
	if metadata != nil {
		t.Errorf("metadata = %#v, want nil when cancellation follows decode", metadata)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("post-decode cancellation error = %v, want context.Canceled", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("post-decode cancellation error also reports deadline: %v", err)
	}
}

func TestOpenCodeSourceDBResolution(t *testing.T) {
	home := "/home/someone"
	cases := []struct {
		name string
		env  []string
		want string
	}{
		{"home", []string{"HOME=" + home}, home + "/.local/share/opencode/opencode.db"},
		{"xdg", []string{"HOME=/x", "XDG_DATA_HOME=/data"}, "/data/opencode/opencode.db"},
		{"absolute db", []string{"HOME=" + home, "OPENCODE_DB=/custom/a.db"}, "/custom/a.db"},
		{"relative db", []string{"HOME=" + home, "OPENCODE_DB=sub/a.db"}, home + "/.local/share/opencode/sub/a.db"},
		{"relative db with xdg", []string{"HOME=/x", "XDG_DATA_HOME=/data", "OPENCODE_DB=sub/a.db"}, "/data/opencode/sub/a.db"},
		{"memory", []string{"HOME=" + home, "OPENCODE_DB=:memory:"}, ":memory:"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := openCodeSourceDB(c.env); got != c.want {
				t.Errorf("openCodeSourceDB = %q, want %q", got, c.want)
			}
		})
	}
	// Relative XDG_DATA_HOME and OPENCODE_DB resolve against the process cwd, like the CLI.
	relWant1, _ := filepath.Abs("reldata/opencode/opencode.db")
	if got := openCodeSourceDB([]string{"HOME=/x", "XDG_DATA_HOME=reldata"}); got != relWant1 {
		t.Errorf("relative xdg: got %q want %q", got, relWant1)
	}
	relWant2, _ := filepath.Abs("reldata/opencode/rel.db")
	if got := openCodeSourceDB([]string{"HOME=/x", "XDG_DATA_HOME=reldata", "OPENCODE_DB=rel.db"}); got != relWant2 {
		t.Errorf("relative db: got %q want %q", got, relWant2)
	}
}

func TestListModelsOpenCodeRespectsOpenCodeDBPath(t *testing.T) {
	t.Run("absolute", func(t *testing.T) {
		customDB := filepath.Join(t.TempDir(), "custom", "a.db")
		if err := os.MkdirAll(filepath.Dir(customDB), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(customDB, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
		exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
		deps := catalogTestDeps(t)
		deps.env = withEnv(deps.env, "OPENCODE_DB="+customDB)
		deps.opencodeExe = exe
		deps.metadataURL = "https://models.dev.test/api.json"
		deps.httpDoer = openCodeMetadataDoer(t)
		got, err := listModels(context.Background(), core.AgentOpenCode, deps)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != "providera/vision" {
			t.Fatalf("models = %#v", got)
		}
		recs := readCatalogRecords(t, recPath)
		for _, rec := range recs {
			assertOpenCodeEnv(t, rec, customDB)
		}
		assertPrivateRootRemoved(t, recs[0])
	})

	t.Run("relative", func(t *testing.T) {
		home := t.TempDir()
		relDB := filepath.Join(home, ".local", "share", "opencode", "sub", "a.db")
		if err := os.MkdirAll(filepath.Dir(relDB), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(relDB, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
		exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
		deps := catalogTestDeps(t)
		deps.env = withEnv(deps.env, "HOME="+home, "OPENCODE_DB=sub/a.db")
		deps.opencodeExe = exe
		deps.metadataURL = "https://models.dev.test/api.json"
		deps.httpDoer = openCodeMetadataDoer(t)
		got, err := listModels(context.Background(), core.AgentOpenCode, deps)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != "providera/vision" {
			t.Fatalf("models = %#v", got)
		}
		recs := readCatalogRecords(t, recPath)
		for _, rec := range recs {
			assertOpenCodeEnv(t, rec, relDB)
		}
		assertPrivateRootRemoved(t, recs[0])
	})

	for _, tc := range []struct {
		name string
		db   string
	}{
		{name: "memory means private default", db: ":memory:"},
		{name: "missing configured DB means private default", db: filepath.Join(t.TempDir(), "missing.db")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
			deps := catalogTestDeps(t)
			deps.env = withEnv(deps.env, "OPENCODE_DB="+tc.db)
			deps.opencodeExe = exe
			deps.metadataURL = "https://models.dev.test/api.json"
			deps.httpDoer = openCodeMetadataDoer(t)
			got, err := listModels(context.Background(), core.AgentOpenCode, deps)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].ID != "providera/vision" {
				t.Fatalf("models = %#v", got)
			}
			recs := readCatalogRecords(t, recPath)
			for _, rec := range recs {
				assertOpenCodeEnv(t, rec, "")
			}
			assertPrivateRootRemoved(t, recs[0])
		})
	}
}

func TestListModelsOpenCodeSourceDBErrors(t *testing.T) {
	t.Run("special file", func(t *testing.T) {
		home := t.TempDir()
		dbDir := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			t.Fatal(err)
		}
		exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
		deps := catalogTestDeps(t)
		deps.env = withEnv(deps.env, "HOME="+home)
		deps.opencodeExe = exe
		_, err := listModels(context.Background(), core.AgentOpenCode, deps)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Fatalf("special-file error = %v", err)
		}
		if _, statErr := os.Stat(recPath); !os.IsNotExist(statErr) {
			t.Errorf("CLI ran despite unusable source DB path: %v", statErr)
		}
	})

	t.Run("permission error", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root bypasses directory permissions")
		}
		home := t.TempDir()
		dbPath := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
		dbDir := filepath.Dir(dbPath)
		if err := os.MkdirAll(dbDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dbPath, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dbDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dbDir, 0o700) })
		exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
		deps := catalogTestDeps(t)
		deps.env = withEnv(deps.env, "HOME="+home)
		deps.opencodeExe = exe
		_, err := listModels(context.Background(), core.AgentOpenCode, deps)
		if err == nil || !strings.Contains(err.Error(), "cannot access OpenCode login database") {
			t.Fatalf("permission error = %v", err)
		}
		if _, statErr := os.Stat(recPath); !os.IsNotExist(statErr) {
			t.Errorf("CLI ran despite unreadable source DB path: %v", statErr)
		}
	})
}

func TestListModelsOpenCodeCLIStderrNotIncluded(t *testing.T) {
	secret := "unknown login token oc_secret_login_token"
	exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", secret, 42)
	var calls atomic.Int32
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return catalogHTTPResponse(http.StatusInternalServerError, "metadata must not be fetched"), nil
	})
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil || !strings.Contains(err.Error(), "exit status 42") {
		t.Fatalf("failure error = %v, want exit status 42", err)
	}
	for _, leaked := range []string{secret, "oc_secret_login_token", "unknown login"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("error leaks OpenCode stderr %q: %q", leaked, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("metadata fetched after failed CLI: %d calls", calls.Load())
	}
	recs := readCatalogRecords(t, recPath)
	if len(recs) != 2 {
		t.Fatalf("recorded %d invocations, want 2", len(recs))
	}
	assertPrivateRootRemoved(t, recs[0])
}

func TestListModelsOpenCodeVersionGate(t *testing.T) {
	failure := []struct {
		name    string
		version string
	}{
		{name: "below minimum", version: "opencode v2.2.5\n"},
		{name: "unparseable", version: "opencode dev\n"},
		{name: "two fields", version: "opencode v2.5\n"},
	}
	for _, tc := range failure {
		t.Run(tc.name, func(t *testing.T) {
			exe, recPath := writeOpenCodeCLI(t, tc.version, "providera/vision\n", "", 0)
			var calls atomic.Int32
			deps := catalogTestDeps(t)
			deps.opencodeExe = exe
			deps.metadataURL = "https://models.dev.test/api.json"
			deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return catalogHTTPResponse(http.StatusInternalServerError, "metadata must not be fetched"), nil
			})
			_, err := listModels(context.Background(), core.AgentOpenCode, deps)
			if err == nil || !strings.Contains(err.Error(), "OpenCode v2.2.6 or newer") {
				t.Fatalf("version gate error = %v, want requirement message", err)
			}
			if calls.Load() != 0 {
				t.Errorf("metadata fetched despite unsupported version: %d calls", calls.Load())
			}
			recs := readCatalogRecords(t, recPath)
			if len(recs) != 1 || recs[0].args != "--version" {
				t.Fatalf("invocations = %#v, want only --version", recs)
			}
			assertPrivateRootRemoved(t, recs[0])
		})
	}

	t.Run("minimum supported accepted", func(t *testing.T) {
		exe, recPath := writeOpenCodeCLI(t, "opencode v2.2.6\n", "providera/vision\n", "", 0)
		deps := catalogTestDeps(t)
		deps.opencodeExe = exe
		deps.metadataURL = "https://models.dev.test/api.json"
		deps.httpDoer = openCodeMetadataDoer(t)
		got, err := listModels(context.Background(), core.AgentOpenCode, deps)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != "providera/vision" {
			t.Fatalf("models = %#v", got)
		}
		recs := readCatalogRecords(t, recPath)
		if len(recs) != 2 || recs[1].args != "models --standalone --log-level none" {
			t.Fatalf("invocations = %#v", recs)
		}
		assertPrivateRootRemoved(t, recs[0])
	})
}

func TestParseOpenCodeVersion(t *testing.T) {
	tests := []struct {
		in   string
		want [3]int
		ok   bool
	}{
		{in: "opencode v2.5.0\n", want: [3]int{2, 5, 0}, ok: true},
		{in: "2.2.6", want: [3]int{2, 2, 6}, ok: true},
		{in: "v2.10.3\n", want: [3]int{2, 10, 3}, ok: true},
		{in: "dev", ok: false},
		{in: "2.5", ok: false},
		{in: "2.5.0-beta.1", ok: false},
		{in: "-1.2.3", ok: false},
		{in: "+2.5.0", ok: false},
		{in: "2.5.-0", ok: false},
		{in: "2.+5.0", ok: false},
		{in: "2.5.0.1", ok: false},
	}
	for _, tt := range tests {
		got, ok := parseOpenCodeVersion([]byte(tt.in))
		if ok != tt.ok || (ok && got != tt.want) {
			t.Errorf("parseOpenCodeVersion(%q) = %v, %v; want %v, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
	if openCodeVersionAtLeast([3]int{2, 2, 5}, [3]int{2, 2, 6}) {
		t.Error("2.2.5 should be below 2.2.6")
	}
	for _, v := range [][3]int{{2, 2, 6}, {2, 3, 0}, {2, 10, 0}, {3, 0, 0}} {
		if !openCodeVersionAtLeast(v, [3]int{2, 2, 6}) {
			t.Errorf("%v should satisfy 2.2.6", v)
		}
	}
	if openCodeVersionAtLeast([3]int{1, 99, 99}, [3]int{2, 2, 6}) {
		t.Error("1.99.99 should be below 2.2.6")
	}
}

func TestOpenCodeVisionEvidence(t *testing.T) {
	imageModalities := `{"input":["text","image/png"],"output":["text"]}`
	textModalities := `{"input":["text"],"output":["text"]}`
	responsesAPI := `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}}`
	messagesAPI := `{"messages":{"sdk":{"opencodeai":"@opencode/ai/providers/anthropic"}}}`
	interactionsAPI := `{"interactions":{"sdk":{"opencodeai":"@opencode/ai/providers/google/interactions"}}}`
	model := func(kind, modalities, api, recommended string) string {
		rec := ""
		if recommended != "" {
			rec = `,"recommended_api":` + recommended
		}
		return fmt.Sprintf(`{"id":"test","name":"Test Model","type":%q,"modalities":%s,"api":%s%s}`, kind, modalities, api, rec)
	}
	tests := []struct {
		name     string
		provider string
		raw      string
		want     bool
	}{
		{name: "responses carries image", raw: model("chat", imageModalities, responsesAPI, `"responses"`), want: true},
		{name: "messages carries image", raw: model("chat", `{"input":["text","image/jpeg"],"output":["text"]}`, messagesAPI, `"messages"`), want: true},
		{name: "interactions carries image", raw: model("chat", `{"input":["text","image/webp"],"output":["text"]}`, interactionsAPI, `"interactions"`), want: true},
		{name: "ambiguous cloudflare wrapper messages rejected", raw: model("chat", imageModalities, `{"messages":{"sdk":{"opencodeai":"@opencode/ai/providers/cloudflare-ai-gateway"}}}`, `"messages"`), want: false},
		{name: "ambiguous cloudflare wrapper responses rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/cloudflare-ai-gateway"}}}`, `"responses"`), want: false},
		{name: "fixed xai wrapper responses", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/xai"}}}`, `"responses"`), want: true},
		{name: "text only rejected", raw: model("chat", textModalities, responsesAPI, `"responses"`), want: false},
		{name: "empty input rejected", raw: model("chat", `{"input":[],"output":["text"]}`, responsesAPI, `"responses"`), want: false},
		{name: "legacy attachment has no v2 fallback", raw: `{"id":"test","name":"Test","type":"chat","attachment":true,"api":` + responsesAPI + `,"recommended_api":"responses"}`, want: false},
		{name: "legacy capabilities has no v2 fallback", raw: `{"id":"test","name":"Test","type":"chat","capabilities":{"input":{"image":true}},"api":` + responsesAPI + `,"recommended_api":"responses"}`, want: false},
		{name: "non-chat rejected", raw: model("image", imageModalities, responsesAPI, `"responses"`), want: false},
		{name: "recommended chat drops despite responses first", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"chat-completions":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}}}`, `"chat-completions"`), want: false},
		{name: "recommended responses wins over earlier chat", raw: model("chat", imageModalities, `{"chat-completions":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}},"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}}`, `"responses"`), want: true},
		{name: "ineligible recommended rejected", raw: model("chat", imageModalities, `{"chat-completions":{"sdk":{}},"messages":{"sdk":{"opencodeai":"@opencode/ai/providers/anthropic"}}}`, `"chat-completions"`), want: false},
		{name: "missing recommended uses first eligible", raw: model("chat", imageModalities, `{"chat-completions":{"sdk":{}},"messages":{"sdk":{"opencodeai":"@opencode/ai/providers/anthropic"}}}`, ``), want: true},
		{name: "malformed recommended rejected without fallback", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"messages":{"sdk":{"opencodeai":"@opencode/ai/providers/anthropic"}}}`, `7`), want: false},
		{name: "unknown recommended rejected without fallback", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"messages":{"sdk":{"opencodeai":"@opencode/ai/providers/anthropic"}}}`, `"future"`), want: false},
		{name: "google-vertex ignores recommendation", provider: "google-vertex", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/google-vertex/responses"}},"chat-completions":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}}}`, `"chat-completions"`), want: true},
		{name: "route modalities image", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"input":["text","image/png"],"output":["text"]}}}`, `"responses"`), want: true},
		{name: "route modalities text rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"input":["text"],"output":["text"]}}}`, `"responses"`), want: false},
		{name: "route modalities empty rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"input":[],"output":["text"]}}}`, `"responses"`), want: false},
		{name: "route modalities malformed rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"input":"image/png","output":["text"]}}}`, `"responses"`), want: false},
		{name: "route modalities missing input rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"output":["text"]}}}`, `"responses"`), want: false},
		{name: "unknown protocol rejected", raw: model("chat", imageModalities, `{"mystery":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}}`, `"mystery"`), want: false},
		{name: "mismatched sdk rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}}}`, `"responses"`), want: false},
		{name: "unknown sdk rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/future/responses"}}}`, `"responses"`), want: false},
		{name: "ai sdk only rejected", raw: model("chat", imageModalities, `{"messages":{"sdk":{"aisdk":"gitlab-ai-provider"}}}`, `"messages"`), want: false},
		{name: "malformed sdk rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":"opencodeai"}}`, `"responses"`), want: false},
		{name: "malformed route entry rejected", raw: model("chat", imageModalities, `{"responses":null}`, `"responses"`), want: false},
		{name: "malformed base_url rejects native route and alternate", raw: model("chat", imageModalities, `{"responses":{"base_url":7,"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"chat-completions":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}}}`, `"responses"`), want: false},
		{name: "malformed capabilities rejects native route and alternate", raw: model("chat", imageModalities, `{"responses":{"capabilities":"bad","sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"chat-completions":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}}}`, `"responses"`), want: false},
		{name: "malformed compatibility rejects native route and alternate", raw: model("chat", imageModalities, `{"responses":{"compatibility":[],"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"chat-completions":{"sdk":{"opencodeai":"@opencode/ai/providers/openai-compatible"}}}`, `"responses"`), want: false},
		{name: "malformed capabilities inner field rejects route", raw: model("chat", imageModalities, `{"responses":{"capabilities":{"tools":{"freeform":"bad"}},"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}}`, `"responses"`), want: false},
		{name: "malformed compatibility inner field rejects route", raw: model("chat", imageModalities, `{"responses":{"compatibility":{"media_input":7},"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}}`, `"responses"`), want: false},
		{name: "malformed alternate route fails closed", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"chat-completions":{"sdk":"bad"}}`, `"responses"`), want: false},
		{name: "missing sdk rejected", raw: model("chat", imageModalities, `{"responses":{}}`, `"responses"`), want: false},
		{name: "malformed model modalities output rejected", raw: `{"id":"test","name":"Test","type":"chat","modalities":{"input":["text","image/png"],"output":"text"},"api":` + responsesAPI + `,"recommended_api":"responses"}`, want: false},
		{name: "missing model modalities output rejected", raw: `{"id":"test","name":"Test","type":"chat","modalities":{"input":["text","image/png"]},"api":` + responsesAPI + `,"recommended_api":"responses"}`, want: false},
		{name: "malformed model modalities input rejected", raw: `{"id":"test","name":"Test","type":"chat","modalities":{"input":"image/png","output":["text"]},"api":` + responsesAPI + `,"recommended_api":"responses"}`, want: false},
		{name: "route modalities optional output accepted", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"input":["text","image/png"]}}}`, `"responses"`), want: true},
		{name: "route modalities malformed output rejected", raw: model("chat", imageModalities, `{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"},"modalities":{"input":["text","image/png"],"output":"text"}}}`, `"responses"`), want: false},
		{name: "duplicate route key rejected", raw: `{"id":"test","name":"Test","type":"chat","modalities":` + imageModalities + `,"api":{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}},"responses":{"sdk":{}}},"recommended_api":"responses"}`, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m openCodeModelMetadata
			if err := json.Unmarshal([]byte(tt.raw), &m); err != nil {
				t.Fatalf("decode test metadata: %v", err)
			}
			provider := tt.provider
			if provider == "" {
				provider = "providera"
			}
			if got := openCodeModelSupportsVision(provider, m); got != tt.want {
				t.Errorf("openCodeModelSupportsVision = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestOpenCodeKimiDroppedMuseKept(t *testing.T) {
	var metadata map[string]openCodeProviderMetadata
	if err := json.Unmarshal([]byte(catalogFixture(t, "models-dev.json")), &metadata); err != nil {
		t.Fatal(err)
	}
	ids, err := parseOpenCodeIDs([]byte("opencode-go/kimi-k3.1-pro\nopencode-go/muse-ember-1.1\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := intersectOpenCodeModels(ids, metadata)
	want := []core.ModelInfo{{ID: "opencode-go/muse-ember-1.1", Name: "Muse Ember 1.1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
}

func TestOpenCodeDeclaredIdentityMustMatchCLI(t *testing.T) {
	modelJSON := func(id string) string {
		return fmt.Sprintf(`{"id":%q,"type":"chat","name":"Muse Ember 1.1","release_date":"2026-01-01","modalities":{"input":["text","image/png"],"output":["text"]},"api":{"responses":{"sdk":{"opencodeai":"@opencode/ai/providers/openai/responses"}}},"recommended_api":"responses"}`, id)
	}
	ids, err := parseOpenCodeIDs([]byte("opencode-go/muse-ember-1.1\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		providerID string
		modelKey   string
		modelID    string
		want       []core.ModelInfo
	}{
		{name: "matching declared ids", providerID: "opencode-go", modelKey: "muse-ember-1.1", modelID: "muse-ember-1.1", want: []core.ModelInfo{{ID: "opencode-go/muse-ember-1.1", Name: "Muse Ember 1.1"}}},
		{name: "provider id mismatch", providerID: "other", modelKey: "muse-ember-1.1", modelID: "muse-ember-1.1", want: []core.ModelInfo{}},
		{name: "provider id missing", providerID: "", modelKey: "muse-ember-1.1", modelID: "muse-ember-1.1", want: []core.ModelInfo{}},
		{name: "model id mismatch", providerID: "opencode-go", modelKey: "muse-ember-1.1", modelID: "kimi-k3.1-pro", want: []core.ModelInfo{}},
		{name: "borrowed model key", providerID: "opencode-go", modelKey: "kimi-k3.1-pro", modelID: "muse-ember-1.1", want: []core.ModelInfo{}},
		{name: "model id empty", providerID: "opencode-go", modelKey: "muse-ember-1.1", modelID: "", want: []core.ModelInfo{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"opencode-go":{"id":%q,"name":"OpenCode Go","env":[],"models":{%q:%s}}}`, tc.providerID, tc.modelKey, modelJSON(tc.modelID))
			var metadata map[string]openCodeProviderMetadata
			if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
				t.Fatal(err)
			}
			if got := intersectOpenCodeModels(ids, metadata); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("models = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestOpenCodeMalformedModelDoesNotDropCatalog(t *testing.T) {
	raw := `{"providera":{"id":"providera","name":"Provider A","env":[],"models":{` +
		`"broken":{"name":"Broken","type":"chat","modalities":{"input":"image/png","output":["text"]}},` +
		`"vision":` + openCodeVisionModelJSON + `}}}`
	var metadata map[string]openCodeProviderMetadata
	if err := json.Unmarshal([]byte(raw), &metadata); err != nil {
		t.Fatal(err)
	}
	ids := []openCodeID{{provider: "providera", model: "broken", full: "providera/broken"}, {provider: "providera", model: "vision", full: "providera/vision"}}
	got := intersectOpenCodeModels(ids, metadata)
	want := []core.ModelInfo{{ID: "providera/vision", Name: "Provider A Vision"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
}

func TestListModelsOpenCodeMissingCLI(t *testing.T) {
	deps := catalogTestDeps(t)
	deps.opencodeExe = filepath.Join(t.TempDir(), "missing-opencode")
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("missing OpenCode CLI succeeded")
	}
	if !strings.Contains(err.Error(), "opencode model catalog") {
		t.Fatalf("error = %q", err)
	}
}

func TestListModelsOpenCodeMalformedCLIOutput(t *testing.T) {
	exe, _ := writeOpenCodeCLI(t, "opencode v2.5.0\n", "not-a-model\nprovidera/vision\n", "", 0)
	var calls atomic.Int32
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return catalogHTTPResponse(http.StatusOK, catalogFixture(t, "models-dev.json")), nil
	})
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("malformed OpenCode output succeeded")
	}
	if calls.Load() != 0 {
		t.Errorf("metadata fetched despite malformed CLI output: %d calls", calls.Load())
	}
}

func TestListModelsOpenCodeOutputLimit(t *testing.T) {
	exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", opencodeTestOutput(), "", 0)
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.maxCommand = 64
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("output-limit error = %v", err)
	}
	recs := readCatalogRecords(t, recPath)
	if len(recs) != 2 {
		t.Fatalf("recorded %d invocations, want version plus failing models", len(recs))
	}
	assertPrivateRootRemoved(t, recs[0])
}

func TestListModelsOpenCodeTimeoutStopsProcess(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "opencode")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then\n" +
		"  printf 'opencode v2.5.0\\n'\n" +
		"  exit 0\n" +
		"fi\n" +
		"exec sleep 30\n"
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.commandTimeout = 250 * time.Millisecond
	start := time.Now()
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error = %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout error does not wrap DeadlineExceeded: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("timeout took %s", elapsed)
	}
}

func listOpenCodeModelsWithMetadata(t *testing.T, status int, body string) ([]core.ModelInfo, error) {
	t.Helper()
	exe, _ := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogHTTPResponse(status, body), nil
	})
	return listModels(context.Background(), core.AgentOpenCode, deps)
}

func TestListModelsOpenCodeInvalidMetadataShapesFailClosed(t *testing.T) {
	secret := "sk-shape-test-secret"
	blob := strings.Repeat("q", 96)
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{name: "missing body", body: "", want: "response is not valid metadata"},
		{name: "malformed", body: `{"providera": broken api_key=` + secret + " " + blob, want: "response is not valid metadata"},
		{name: "wrong JSON type", body: `[]`, want: "response is not valid metadata"},
		{name: "null", body: `null`, want: "response is missing or empty"},
		{name: "empty object", body: `{}`, want: "response is missing or empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := listOpenCodeModelsWithMetadata(t, http.StatusOK, tc.body)
			if err == nil {
				t.Fatal("invalid metadata succeeded")
			}
			if got != nil {
				t.Errorf("models = %#v, want nil", got)
			}
			for _, want := range []string{"opencode model metadata unavailable", "image-capable models cannot be verified", tc.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want %q", err, want)
				}
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), blob) {
				t.Errorf("error leaks metadata body: %q", err)
			}
		})
	}
}

func TestListModelsOpenCodeMalformedMetadataDoesNotLeakBody(t *testing.T) {
	exe, _ := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
	secret := "sk-metadata-test-secret"
	blob := strings.Repeat("z", 96)
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, fmt.Sprintf(`{"providera": broken api_key=%s %s`, secret, blob)), nil
	})
	got, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("malformed metadata succeeded")
	}
	if got != nil {
		t.Errorf("models = %#v, want nil", got)
	}
	if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), blob) {
		t.Errorf("error leaks metadata body: %q", err)
	}
}

func TestListModelsOpenCodeMetadataUnavailable(t *testing.T) {
	exe, _ := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
	secret := "sk-status-test-secret"
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusBadGateway, secret), nil
	})
	got, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("unavailable metadata succeeded")
	}
	if got != nil {
		t.Errorf("models = %#v, want nil", got)
	}
	for _, want := range []string{"opencode model metadata unavailable", "image-capable models cannot be verified", "status 502"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want %q", err, want)
		}
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("error leaks response body: %q", err)
	}
}

func TestListModelsOpenCodeMetadataTimeout(t *testing.T) {
	exe, _ := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogTimeoutDoer()
	deps.httpTimeout = 100 * time.Millisecond
	got, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("metadata timeout error = %v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("metadata timeout does not wrap DeadlineExceeded: %v", err)
	}
	if got != nil {
		t.Errorf("models = %#v, want nil", got)
	}
}

func TestListModelsOpenCodeMetadataSizeLimit(t *testing.T) {
	exe, _ := writeOpenCodeCLI(t, "opencode v2.5.0\n", "providera/vision\n", "", 0)
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, strings.Repeat(" ", 512)), nil
	})
	deps.maxMetadata = 128
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("metadata size error = %v", err)
	}
}

func TestParseOpenCodeIDsRejectsWhitespaceAndDuplicates(t *testing.T) {
	bad := []string{
		"providera/vision extra\n",
		"-provider/vision\n",
		"providera/\n",
		"/vision\n",
		"providera/vision\x00\n",
	}
	for _, input := range bad {
		if _, err := parseOpenCodeIDs([]byte(input)); err == nil {
			t.Errorf("parseOpenCodeIDs(%q) succeeded", input)
		}
	}
	ids, err := parseOpenCodeIDs([]byte("providera/group/model\nprovidera/group/model\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0].provider != "providera" || ids[0].model != "group/model" || ids[0].full != "providera/group/model" {
		t.Fatalf("ids = %#v", ids)
	}
}

func TestParseCodexCatalogRejectsMalformedEntries(t *testing.T) {
	got, err := parseCodexCatalog([]byte(`{"models":[
		{"slug":"ok-vision","display_name":"","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"ok-vision","display_name":"Duplicate","visibility":"list","priority":2,"input_modalities":["image"]},
		{"slug":"-flag","display_name":"Flag","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"has space","display_name":"Space","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"ctrl\u0000","display_name":"Ctrl","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"hidden","display_name":"Hidden","visibility":"hide","priority":1,"input_modalities":["image"]},
		{"slug":"text","display_name":"Text","visibility":"list","priority":1,"input_modalities":["text"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []core.ModelInfo{{ID: "ok-vision", Name: "ok-vision"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %#v, want %#v", got, want)
	}
	if _, err := parseCodexCatalog([]byte(`{"models":[]} trailing`)); err == nil {
		t.Fatal("trailing catalog JSON accepted")
	}
}

func TestParseCodexCatalogRequiresModelsArray(t *testing.T) {
	for _, input := range []string{
		`{}`,
		`{"models":null}`,
		`{"models":{}}`,
		`{"models":"x"}`,
		`{"models":[{"slug":1}]}`,
	} {
		if _, err := parseCodexCatalog([]byte(input)); err == nil {
			t.Errorf("parseCodexCatalog(%s) succeeded, want malformed error", input)
		}
	}
	got, err := parseCodexCatalog([]byte(`{"models":[]}`))
	if err != nil || len(got) != 0 {
		t.Fatalf("empty models array = %#v, %v; want empty list without error", got, err)
	}
}

func TestModelDisplayNamesSanitizedAndBounded(t *testing.T) {
	longWords := strings.Repeat("word ", 100)
	codex, err := parseCodexCatalog([]byte(`{"models":[
		{"slug":"ctrl","display_name":"bad\u001b[31m\nname\u0000","visibility":"list","priority":1,"input_modalities":["image"]},
		{"slug":"empty","display_name":"\u0000\u001b[0m \t\n","visibility":"list","priority":2,"input_modalities":["image"]},
		{"slug":"blob","display_name":"` + strings.Repeat("a", 96) + `","visibility":"list","priority":3,"input_modalities":["image"]},
		{"slug":"words","display_name":"` + longWords + `","visibility":"list","priority":4,"input_modalities":["image"]}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(codex) != 4 {
		t.Fatalf("codex models = %#v", codex)
	}
	if codex[0].Name != "bad name" {
		t.Errorf("codex control name = %q, want %q", codex[0].Name, "bad name")
	}
	if codex[1].Name != "empty" {
		t.Errorf("codex empty name = %q, want slug fallback %q", codex[1].Name, "empty")
	}
	if codex[2].Name != "[redacted]" {
		t.Errorf("codex blob name = %q, want redacted", codex[2].Name)
	}
	if n := len([]rune(codex[3].Name)); n > 401 || !strings.HasPrefix(codex[3].Name, "…") {
		t.Errorf("codex long name is not bounded: %d runes, %q", n, codex[3].Name)
	}

	ids := []openCodeID{
		{provider: "p", model: "ctrl", full: "p/ctrl"},
		{provider: "p", model: "empty", full: "p/empty"},
		{provider: "p", model: "blob", full: "p/blob"},
		{provider: "p", model: "words", full: "p/words"},
	}
	visionModel := func(id, name string) openCodeModelMetadata {
		return openCodeModelMetadata{
			ID:         id,
			Name:       name,
			Type:       "chat",
			Modalities: &openCodeModalities{Input: []string{"text", "image/png"}},
			Routes: []openCodeAPIRoute{{
				protocol: "responses",
				entry: openCodeAPIEntry{SDK: openCodeAPISDK{
					OpenCodeAI: "@opencode/ai/providers/openai/responses",
				}},
			}},
			RecommendedAPI: json.RawMessage(`"responses"`),
			valid:          true,
		}
	}
	metadata := map[string]openCodeProviderMetadata{"p": {ID: "p", Models: map[string]openCodeModelMetadata{
		"ctrl":  visionModel("ctrl", "bad\x1b[31m\nname\x00"),
		"empty": visionModel("empty", "\x00\x1b[0m \t\n"),
		"blob":  visionModel("blob", strings.Repeat("z", 96)),
		"words": visionModel("words", longWords),
	}}}
	openCode := intersectOpenCodeModels(ids, metadata)
	if len(openCode) != 4 {
		t.Fatalf("openCode models = %#v", openCode)
	}
	if openCode[0].Name != "bad name" {
		t.Errorf("openCode control name = %q, want %q", openCode[0].Name, "bad name")
	}
	if openCode[1].Name != "empty" {
		t.Errorf("openCode empty name = %q, want ID fallback %q", openCode[1].Name, "empty")
	}
	if openCode[2].Name != "[redacted]" {
		t.Errorf("openCode blob name = %q, want redacted", openCode[2].Name)
	}
	if n := len([]rune(openCode[3].Name)); n > 401 || !strings.HasPrefix(openCode[3].Name, "…") {
		t.Errorf("openCode long name is not bounded: %d runes, %q", n, openCode[3].Name)
	}
}
