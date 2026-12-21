//go:build !windows

package agent

// Catalog tests that run fake CLIs written as /bin/sh scripts, or check Linux paths.

import (
	"context"
	"errors"
	"fmt"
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
		{ID: "other/vision", Name: "Other Vision", Default: true},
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
