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
		"OPENCODE_API_KEY", "OPENCODE_CONFIG_CONTENT", "OPENCODE_MODELS_URL",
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
			map[string]any{"action": "integration.connect", "resource": "*", "effect": "deny"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("isolated OpenCode config = %#v, want %#v", got, want)
	}
	if strings.Contains(raw, `"integration.use"`) {
		t.Errorf("isolated OpenCode config must not deny integration.use wildcard: %s", raw)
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
		"providera/cap-array",
		"providera/cap-text",
		"providera/cap-malformed",
		"providera/cap-bad-input",
		"providera/cap-missing-image",
		"providera/mime",
		"providera/group/model",
		"providera/unknown",
		"other/vision",
		"missing/vision",
		"providera/vision",
	}, "\n") + "\n"
}

func TestListModelsOpenCodeDispatchIntersectsMetadata(t *testing.T) {
	exe, recPath := writeOpenCodeCLI(t, "opencode v2.5.0\n", opencodeTestOutput(), "", 0)
	metadata := catalogFixture(t, "models-dev.json")
	var gotAuth, gotCookie, gotUA atomic.Value
	deps := catalogTestDeps(t)
	deps.opencodeExe = exe
	deps.metadataURL = "https://models.dev.test/api.json"
	deps.httpDoer = catalogDoerFunc(func(req *http.Request) (*http.Response, error) {
		gotAuth.Store(req.Header.Get("Authorization"))
		gotCookie.Store(req.Header.Get("Cookie"))
		gotUA.Store(req.Header.Get("User-Agent"))
		return catalogHTTPResponse(http.StatusOK, metadata), nil
	})

	got, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := []core.ModelInfo{
		{ID: "other/vision", Name: "Other Vision"},
		{ID: "providera/attach", Name: "Provider A Attachment"},
		{ID: "providera/cap-array", Name: "Provider A Capability Array"},
		{ID: "providera/cap-object", Name: "Provider A Capability Object"},
		{ID: "providera/group/model", Name: "Provider A Nested Model"},
		{ID: "providera/mime", Name: "Provider A MIME Image"},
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
	modalities := func(input ...string) *openCodeModalities {
		return &openCodeModalities{Input: input}
	}
	tests := []struct {
		name  string
		model openCodeModelMetadata
		want  bool
	}{
		{name: "modalities image", model: openCodeModelMetadata{Modalities: modalities("text", "image")}, want: true},
		{name: "modalities image MIME", model: openCodeModelMetadata{Modalities: modalities("text", "image/png")}, want: true},
		{name: "text only overrides attachment", model: openCodeModelMetadata{Attachment: true, Modalities: modalities("text")}, want: false},
		{name: "empty modalities override attachment", model: openCodeModelMetadata{Attachment: true, Modalities: &openCodeModalities{Input: []string{}}}, want: false},
		{name: "attachment without input evidence", model: openCodeModelMetadata{Attachment: true}, want: true},
		{name: "attachment false without input evidence", model: openCodeModelMetadata{}, want: false},
		{name: "null capabilities are absent", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`null`)}, want: true},
		{name: "capability object image", model: openCodeModelMetadata{Capabilities: []byte(`{"input":{"text":true,"image":true}}`)}, want: true},
		{name: "capability object text overrides attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":{"text":true,"image":false}}`)}, want: false},
		{name: "capability array image", model: openCodeModelMetadata{Capabilities: []byte(`{"input":["text","image"]}`)}, want: true},
		{name: "capability array text", model: openCodeModelMetadata{Capabilities: []byte(`{"input":["text"]}`)}, want: false},
		{name: "malformed capabilities JSON rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":`)}, want: false},
		{name: "array capabilities rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`[]`)}, want: false},
		{name: "scalar capabilities rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`"image"`)}, want: false},
		{name: "numeric capability input rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":7}`)}, want: false},
		{name: "capability object missing image rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":{"text":true}}`)}, want: false},
		{name: "capability object bad bool rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":{"image":true,"text":"yes"}}`)}, want: false},
		{name: "capability array bad element rejects attachment", model: openCodeModelMetadata{Attachment: true, Capabilities: []byte(`{"input":["text",1]}`)}, want: false},
		{name: "malformed capabilities override modalities image", model: openCodeModelMetadata{Modalities: modalities("image"), Capabilities: []byte(`[]`)}, want: false},
		{name: "conflicting explicit input evidence fails closed", model: openCodeModelMetadata{Modalities: modalities("text"), Capabilities: []byte(`{"input":{"image":true}}`)}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := openCodeModelHasImageInput(tt.model); got != tt.want {
				t.Errorf("openCodeModelHasImageInput = %v, want %v", got, tt.want)
			}
		})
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
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("malformed metadata succeeded")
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
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil {
		t.Fatal("unavailable metadata succeeded")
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
	_, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("metadata timeout error = %v", err)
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
	metadata := map[string]openCodeProviderMetadata{"p": {Models: map[string]openCodeModelMetadata{
		"ctrl":  {Name: "bad\x1b[31m\nname\x00", Attachment: true},
		"empty": {Name: "\x00\x1b[0m \t\n", Attachment: true},
		"blob":  {Name: strings.Repeat("z", 96), Attachment: true},
		"words": {Name: longWords, Attachment: true},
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
