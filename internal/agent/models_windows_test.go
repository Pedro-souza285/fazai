package agent

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// catalogCall is what a fake runner saw while the private tree still existed.
type catalogCall struct {
	argv       []string
	dir        string
	env        map[string]string
	dirPrivate error
	dirEmpty   bool
	config     string
}

// fakeCatalogRunner answers each catalog command from out (keyed by the joined arguments after
// the program) and records the call, checking the private tree while the "child" runs. No real
// program is started.
func fakeCatalogRunner(t *testing.T, out map[string]string, calls *[]catalogCall) catalogProcessFunc {
	return func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
		env := map[string]string{}
		for _, kv := range c.Env {
			k, v, _ := strings.Cut(kv, "=")
			if _, dup := env[strings.ToUpper(k)]; dup {
				t.Errorf("duplicate variable %s in the catalog environment", k)
			}
			env[strings.ToUpper(k)] = v
		}
		entries, err := os.ReadDir(c.Dir)
		if err != nil {
			t.Errorf("read catalog working directory: %v", err)
		}
		call := catalogCall{argv: append([]string(nil), c.Argv...), dir: c.Dir, env: env, dirPrivate: winsys.VerifyPrivate(c.Dir), dirEmpty: err == nil && len(entries) == 0}
		if cfg := env["OPENCODE_CONFIG"]; cfg != "" {
			b, err := os.ReadFile(cfg)
			if err != nil {
				t.Errorf("read isolated OpenCode config: %v", err)
			}
			call.config = string(b)
		}
		*calls = append(*calls, call)
		key := strings.Join(c.Argv[1:], " ")
		stdout, ok := out[key]
		if !ok {
			return tools.CmdResult{ExitCode: 99}, nil
		}
		return tools.CmdResult{Stdout: []byte(stdout)}, nil
	}
}

// dummyExe writes a file that resolves as a program but is never run.
func dummyExe(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func requireUnderPrivateParent(t *testing.T, env map[string]string, lad string, keys ...string) string {
	t.Helper()
	parent := strings.ToLower(filepath.Join(lad, "fazai", "private") + `\`)
	root := ""
	for _, k := range keys {
		v := env[k]
		if !strings.HasPrefix(strings.ToLower(v), parent) {
			t.Errorf("%s = %q is not under %s", k, v, parent)
			continue
		}
		r := v[:len(parent)]
		rest := v[len(parent):]
		if i := strings.IndexByte(rest, '\\'); i >= 0 {
			r += rest[:i]
		} else {
			r += rest
		}
		if root == "" {
			root = r
		} else if !strings.EqualFold(root, r) {
			t.Errorf("%s = %q is under another private root than %s", k, v, root)
		}
	}
	return root
}

func TestListModelsCodexWindowsUsesPrivateProfile(t *testing.T) {
	var calls []catalogCall
	deps := catalogTestDeps(t)
	lad := envValue(deps.env, "LOCALAPPDATA")
	deps.env = append(deps.env, `UserProfile=C:\Users\real`, `AppData=C:\Users\real\AppData\Roaming`)
	deps.codexExe = dummyExe(t, "codex.exe")
	deps.runProcess = fakeCatalogRunner(t, map[string]string{"debug models --bundled": catalogFixture(t, "codex-catalog.json")}, &calls)

	got, err := listModels(context.Background(), core.AgentCodex, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("no vision models parsed from the fake catalog")
	}
	if len(calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if !reflect.DeepEqual(c.argv, []string{deps.codexExe, "debug", "models", "--bundled"}) {
		t.Fatalf("argv = %q", c.argv)
	}
	if c.dirPrivate != nil || !c.dirEmpty {
		t.Fatalf("cwd private = %v, empty = %v", c.dirPrivate, c.dirEmpty)
	}
	assertCatalogEnvSafe(t, c.env)
	root := requireUnderPrivateParent(t, c.env, lad, "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "HOME", "CODEX_HOME", "CODEX_SQLITE_HOME")
	if _, err := os.Lstat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("private catalog tree %s survived: %v", root, err)
	}
}

func TestListModelsOpenCodeWindowsUsesPrivateProfile(t *testing.T) {
	var calls []catalogCall
	deps := catalogTestDeps(t)
	lad := envValue(deps.env, "LOCALAPPDATA")
	deps.env = append(deps.env, `USERPROFILE=`+t.TempDir())
	deps.opencodeExe = dummyExe(t, "opencode.exe")
	answers := map[string]string{}
	answers["--version"] = "opencode v2.5.0\n"
	answers["models --standalone --log-level none"] = opencodeTestOutput()
	deps.runProcess = fakeCatalogRunner(t, answers, &calls)
	deps.httpDoer = catalogDoerFunc(func(*http.Request) (*http.Response, error) {
		return catalogHTTPResponse(http.StatusOK, catalogFixture(t, "models-dev.json")), nil
	})

	got, err := listModels(context.Background(), core.AgentOpenCode, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		t.Fatal("no vision models from the fake catalog")
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want --version then models", len(calls))
	}
	var root string
	for _, c := range calls {
		if c.dirPrivate != nil || !c.dirEmpty {
			t.Fatalf("cwd private = %v, empty = %v", c.dirPrivate, c.dirEmpty)
		}
		assertCatalogEnvSafe(t, c.env)
		root = requireUnderPrivateParent(t, c.env, lad, "USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "OPENCODE_CONFIG", "OPENCODE_CONFIG_DIR")
		assertOpenCodeCatalogConfig(t, c.config)
	}
	if _, err := os.Lstat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("private catalog tree %s survived: %v", root, err)
	}
}

func TestListModelsWindowsUnsupportedProgramFailsBeforePrivateState(t *testing.T) {
	deps := catalogTestDeps(t)
	lad := envValue(deps.env, "LOCALAPPDATA")
	deps.codexExe = dummyExe(t, "codex.bat")
	deps.runProcess = func(context.Context, tools.Cmd) (tools.CmdResult, error) {
		t.Fatal("an unsupported program was run")
		return tools.CmdResult{}, nil
	}
	if _, err := listModels(context.Background(), core.AgentCodex, deps); err == nil || !strings.Contains(err.Error(), "codex model catalog") {
		t.Fatalf("listModels = %v", err)
	}
	if _, err := os.Lstat(filepath.Join(lad, "fazai")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("private state was created before resolution failed: %v", err)
	}
}

func TestOpenCodeSourceDBWindowsUsesUserProfile(t *testing.T) {
	home := `C:\Users\someone`
	if got, want := openCodeSourceDB([]string{"UserProfile=" + home}), filepath.Join(home, ".local", "share", "opencode", "opencode.db"); got != want {
		t.Fatalf("openCodeSourceDB = %q, want %q", got, want)
	}
	if got, want := openCodeSourceDB([]string{"USERPROFILE=" + home, `OPENCODE_DB=D:\db\a.db`}), `D:\db\a.db`; got != want {
		t.Fatalf("absolute OPENCODE_DB = %q, want %q", got, want)
	}
}
