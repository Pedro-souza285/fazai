package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// openCodeWindowsFixture is a launch fixture whose LOCALAPPDATA is a test folder, so the session
// tree lands in <temp>\fazai\private and never in the user's real profile. The executables are
// placeholder .exe files: the fake runner never starts them.
type openCodeWindowsFixture struct {
	*openCodeTestFixture
	local string
}

func newOpenCodeWindowsFixture(t *testing.T) *openCodeWindowsFixture {
	t.Helper()
	local := t.TempDir()
	home := t.TempDir()
	dataHome := filepath.Join(home, "xdg-data")
	if err := os.MkdirAll(filepath.Join(dataHome, "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	sourceDB := filepath.Join(dataHome, "opencode", "opencode.db")
	if err := os.WriteFile(sourceDB, []byte("original-login-db-marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	exeDir := t.TempDir()
	exePath := filepath.Join(exeDir, "opencode.exe")
	mcpPath := filepath.Join(exeDir, "fazai.exe")
	for _, p := range []string{exePath, mcpPath} {
		if err := os.WriteFile(p, []byte("MZ placeholder, never run"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Mixed-case names on purpose: Windows treats them as the same variables, and the session
	// environment must hold exactly one private value for each.
	env := []string{
		"Path=" + exeDir,
		"SystemRoot=" + `C:\Windows`,
		"USERPROFILE=" + home,
		"AppData=" + filepath.Join(home, "roaming"),
		"LocalAppData=" + local,
		"TEMP=" + filepath.Join(home, "temp"),
		"tmp=" + filepath.Join(home, "temp"),
		"XDG_DATA_HOME=" + dataHome,
		"OPENCODE_CONFIG_DIR=" + filepath.Join(home, "hostile-config"),
		"FAZAI_SOCKET=" + `C:\evil.sock`,
	}
	return &openCodeWindowsFixture{
		openCodeTestFixture: &openCodeTestFixture{
			memoryRoot: filepath.Join(local, "fazai", "private"),
			home:       home,
			dataHome:   dataHome,
			sourceDB:   sourceDB,
			exePath:    exePath,
			mcpPath:    mcpPath,
			env:        env,
		},
		local: local,
	}
}

// foldedEnv maps upper-cased names to values and fails on any name Windows would see twice.
func foldedEnv(t *testing.T, env []string) map[string]string {
	t.Helper()
	out := make(map[string]string, len(env))
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			t.Fatalf("malformed env entry %q", kv)
		}
		key := strings.ToUpper(k)
		if _, dup := out[key]; dup {
			t.Fatalf("env holds %q twice under Windows name matching", key)
		}
		out[key] = v
	}
	return out
}

// openExclusiveForTest opens path with no sharing, as the stale cleaner does.
func openExclusiveForTest(path string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

func TestPrepareOpenCodeLaunchWindowsPrivateTree(t *testing.T) {
	f := newOpenCodeWindowsFixture(t)
	state := newOpenCodeRunnerState()
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	cleaned := false
	t.Cleanup(func() {
		if !cleaned {
			_ = spec.cleanup()
		}
	})
	root := filepath.Dir(spec.cwd)
	if !strings.EqualFold(filepath.Dir(root), f.memoryRoot) {
		t.Fatalf("session root %q is not directly under %q", root, f.memoryRoot)
	}
	if !strings.HasPrefix(filepath.Base(root), openCodeSessionMemoryPrefix) {
		t.Errorf("session root %q does not use prefix %q", root, openCodeSessionMemoryPrefix)
	}
	for _, sub := range []string{"cwd", "home", "config", "data-home", "tmp"} {
		if _, err := winsys.VerifyPrivateDir(f.local, "fazai", "private", filepath.Base(root), sub); err != nil {
			t.Errorf("%s is not a verified private directory: %v", sub, err)
		}
	}
	privateDB := filepath.Join(root, "data-home", "opencode", "opencode.db")
	for _, file := range []string{
		filepath.Join(root, "config", "opencode.json"),
		filepath.Join(root, "auth-read-config", "opencode.json"),
		filepath.Join(root, "auth-import-config", "opencode.json"),
		privateDB,
	} {
		if err := winsys.VerifyPrivate(file); err != nil {
			t.Errorf("%s is not private: %v", file, err)
		}
	}

	if spec.exe != f.exePath || !reflect.DeepEqual(spec.args, []string{"acp", "--log-level", "none"}) {
		t.Errorf("launch = %q %q, want %q acp --log-level none", spec.exe, spec.args, f.exePath)
	}
	if len(state.calls) != 4 {
		t.Fatalf("calls = %d, want version/export/import/list", len(state.calls))
	}
	for i, call := range state.calls {
		if call.argv[0] != f.exePath {
			t.Errorf("call %d argv[0] = %q, want %q", i, call.argv[0], f.exePath)
		}
		if call.dir != spec.cwd {
			t.Errorf("call %d cwd = %q, want private cwd", i, call.dir)
		}
	}
	if got := foldedEnv(t, state.calls[1].env)["OPENCODE_DB"]; got != f.sourceDB {
		t.Errorf("export OPENCODE_DB = %q, want source %q", got, f.sourceDB)
	}

	env := foldedEnv(t, spec.env)
	for name, want := range map[string]string{
		"USERPROFILE":         filepath.Join(root, "home"),
		"HOME":                filepath.Join(root, "home"),
		"APPDATA":             filepath.Join(root, "config-home"),
		"LOCALAPPDATA":        filepath.Join(root, "data-home"),
		"TEMP":                filepath.Join(root, "tmp"),
		"TMP":                 filepath.Join(root, "tmp"),
		"XDG_DATA_HOME":       filepath.Join(root, "data-home"),
		"OPENCODE_DB":         privateDB,
		"OPENCODE_CONFIG":     filepath.Join(root, "config", "opencode.json"),
		"OPENCODE_CONFIG_DIR": filepath.Join(root, "config"),
	} {
		if env[name] != want {
			t.Errorf("session env %s = %q, want %q", name, env[name], want)
		}
	}
	for name, value := range env {
		if strings.Contains(strings.ToLower(value), strings.ToLower(f.home)) {
			t.Errorf("session env %s = %q still points into the user's profile", name, value)
		}
	}

	// The marker is held for the whole session: a cleaner's exclusive open is refused, and a
	// cleaner pass leaves the live root alone.
	marker := filepath.Join(root, openCodeSessionLockName)
	if h, err := openExclusiveForTest(marker); err == nil {
		_ = windows.CloseHandle(h)
		t.Fatal("session marker could be opened exclusively while the session is live")
	} else if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("exclusive marker open = %v, want sharing violation", err)
	}
	if err := (openCodeStaleCleaner{}).clean(f.local); err != nil {
		t.Fatalf("cleaner during live session: %v", err)
	}
	if _, err := os.Lstat(spec.cwd); err != nil {
		t.Fatalf("cleaner touched the live session: %v", err)
	}

	cleaned = true
	if err := spec.cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if err := spec.cleanup(); err != nil {
		t.Errorf("second cleanup: %v", err)
	}
	requireNoOpenCodeSessionRoots(t, f.memoryRoot)
	if got, err := os.ReadFile(f.sourceDB); err != nil || string(got) != "original-login-db-marker" {
		t.Errorf("source login database changed: %q, %v", got, err)
	}
}

// Session cleanup keeps the marker when a child of the tree is still in use, succeeds on retry,
// and after success never touches a folder later made under the same name.
func TestOpenCodeSessionCleanupWindowsBusyChildRetry(t *testing.T) {
	f := newOpenCodeWindowsFixture(t)
	state := newOpenCodeRunnerState()
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	root := filepath.Dir(spec.cwd)
	marker := filepath.Join(root, openCodeSessionLockName)

	busy := filepath.Join(spec.cwd, "busy")
	if err := os.WriteFile(busy, []byte("held"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(busy)
	if err != nil {
		t.Fatal(err)
	}
	// Opened without delete sharing, as a process still using the tree would hold it.
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var closeOnce sync.Once
	closeBusy := func() error {
		var err error
		closeOnce.Do(func() { err = windows.CloseHandle(h) })
		return err
	}
	t.Cleanup(func() { _ = closeBusy() })

	if err := spec.cleanup(); err == nil {
		t.Fatal("cleanup succeeded while a file in the tree was in use")
	}
	contents, err := os.ReadFile(marker)
	if err != nil || !validOpenCodeMarker(contents) {
		t.Fatalf("marker after failed cleanup = %q, %v; want the valid marker kept", contents, err)
	}
	requireExists(t, busy)

	if err := closeBusy(); err != nil {
		t.Fatal(err)
	}
	if err := spec.cleanup(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	requireGone(t, root)

	// An unrelated, unmarked folder made under the same name afterwards is left alone.
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(root, "unrelated")
	if err := os.WriteFile(unrelated, []byte("not the session's"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := spec.cleanup(); err != nil {
			t.Fatalf("cleanup after success: %v", err)
		}
	}
	if got, err := os.ReadFile(unrelated); err != nil || string(got) != "not the session's" {
		t.Errorf("replacement folder changed: %q, %v", got, err)
	}
}

func TestPrepareOpenCodeLaunchWindowsFailureAndCancelLeaveNoRoot(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*openCodeRunnerState)
		want  string // the exact failure
		calls int    // the stage reached: commands run before it failed
	}{
		{
			name: "version failure",
			setup: func(s *openCodeRunnerState) {
				s.versionResult = &tools.CmdResult{ExitCode: 1, Stderr: []byte(testOpenCodeAccessSecret)}
			},
			want:  "agent: OpenCode version check failed with exit status 1",
			calls: 1,
		},
		{
			name: "import failure after export",
			setup: func(s *openCodeRunnerState) {
				s.importResult = &tools.CmdResult{ExitCode: 1, Stderr: []byte(testOpenCodeRefreshSecret)}
			},
			want:  "agent: OpenCode auth import failed with exit status 1",
			calls: 3,
		},
		{
			name: "import that stores nothing",
			setup: func(s *openCodeRunnerState) {
				s.createDB = false
			},
			want:  "agent: OpenCode auth import credential count does not match the scoped login",
			calls: 4,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpenCodeWindowsFixture(t)
			state := newOpenCodeRunnerState()
			tc.setup(state)
			spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
			if err == nil {
				_ = spec.cleanup()
				t.Fatal("prepare succeeded, want failure")
			}
			if err.Error() != tc.want {
				t.Errorf("err = %q, want %q", err, tc.want)
			}
			if len(state.calls) != tc.calls {
				t.Errorf("commands run = %d, want %d", len(state.calls), tc.calls)
			}
			checkNoSecrets(t, "prepare error", err.Error(), testOpenCodeAuthSecrets...)
			requireNoOpenCodeSessionRoots(t, f.memoryRoot)
		})
	}

	t.Run("cancel during export", func(t *testing.T) {
		f := newOpenCodeWindowsFixture(t)
		state := newOpenCodeRunnerState()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		inner := state.run(t)
		run := func(c context.Context, cmd tools.Cmd) (tools.CmdResult, error) {
			if len(cmd.Argv) > 2 && cmd.Argv[1] == "auth" && cmd.Argv[2] == "export" {
				cancel()
				return tools.CmdResult{Stdout: []byte(testOpenCodeAccessSecret)}, context.Canceled
			}
			return inner(c, cmd)
		}
		_, err := prepareOpenCodeLaunchWithCatalog(ctx, f.options(), run, openCodeTestCatalog(t))
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "agent: OpenCode auth export did not complete") {
			t.Fatalf("err = %v, want the auth export stage canceled", err)
		}
		if len(state.calls) != 1 {
			t.Errorf("commands run before export = %d, want only the version check", len(state.calls))
		}
		checkNoSecrets(t, "cancel error", err.Error(), testOpenCodeAuthSecrets...)
		requireNoOpenCodeSessionRoots(t, f.memoryRoot)
	})
}

func TestPrepareOpenCodeLaunchWindowsRefusesForeignPrivateParent(t *testing.T) {
	f := newOpenCodeWindowsFixture(t)
	// A properly protected fazai folder, then only its private child broadened.
	if _, err := winsys.MkdirPrivate(f.local, "fazai", "private"); err != nil {
		t.Fatal(err)
	}
	setBroadDACLForTest(t, filepath.Join(f.local, "fazai", "private"))
	state := newOpenCodeRunnerState()
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), f.options(), state.run(t), openCodeTestCatalog(t))
	if err == nil {
		_ = spec.cleanup()
		t.Fatal("prepare used a private folder that grants Everyone access")
	}
	// newPrivateDirIn reports each candidate's reason as text, so match winsys's wording.
	if !strings.Contains(err.Error(), winsys.ErrNotPrivate.Error()) {
		t.Errorf("err = %v, want the private folder refused as %q", err, winsys.ErrNotPrivate)
	}
	if len(state.calls) != 0 {
		t.Errorf("commands ran without a verified private tree: %d", len(state.calls))
	}
	entries, err := os.ReadDir(filepath.Join(f.local, "fazai", "private"))
	if err != nil || len(entries) != 0 {
		t.Errorf("broadened folder holds %v (%v), want nothing created in it", entries, err)
	}
}

// A missing Windows executable fails at the first resolution, before any private state or
// catalog query, wrapping os.ErrNotExist with the catalog's prefix callers already match.
func TestPrepareOpenCodeLaunchWindowsMissingExecutable(t *testing.T) {
	f := newOpenCodeWindowsFixture(t)
	opts := f.options()
	opts.Executable = filepath.Join(t.TempDir(), "opencode.exe")
	catalogCalled := false
	catalog := func(context.Context, core.AgentKind, catalogDeps) ([]core.ModelInfo, error) {
		catalogCalled = true
		return nil, errors.New("catalog must not run")
	}
	state := newOpenCodeRunnerState()
	_, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), catalog)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want it to wrap os.ErrNotExist", err)
	}
	if !strings.HasPrefix(err.Error(), "opencode model catalog: ") || !strings.Contains(err.Error(), opts.Executable) {
		t.Errorf("err = %q, want the catalog prefix and the missing path", err)
	}
	if catalogCalled || len(state.calls) != 0 {
		t.Errorf("catalog ran %v, commands %d; want neither", catalogCalled, len(state.calls))
	}
	if _, err := os.Lstat(filepath.Join(f.local, "fazai")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("private state was created: %v", err)
	}
}

// Without XDG_DATA_HOME the source login database is OpenCode's own default on Windows,
// %USERPROFILE%\.local\share\opencode\opencode.db (xdg-basedir over os.homedir), the same path the
// health probe checks; a stray HOME (Git Bash, MSYS) must not redirect it.
func TestPrepareOpenCodeLaunchWindowsSourceDBFromUserProfile(t *testing.T) {
	f := newOpenCodeWindowsFixture(t)
	profileDB := filepath.Join(f.home, ".local", "share", "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(profileDB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profileDB, []byte("profile-login-db-marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := f.options()
	var env []string
	for _, kv := range opts.Env {
		if !strings.HasPrefix(strings.ToUpper(kv), "XDG_DATA_HOME=") {
			env = append(env, kv)
		}
	}
	opts.Env = append(env, "HOME="+filepath.Join(t.TempDir(), "msys-home"))
	state := newOpenCodeRunnerState()
	spec, err := prepareOpenCodeLaunchWithCatalog(context.Background(), opts, state.run(t), openCodeTestCatalog(t))
	if err != nil {
		t.Fatalf("prepareOpenCodeLaunch: %v", err)
	}
	t.Cleanup(func() { _ = spec.cleanup() })
	if len(state.calls) < 2 {
		t.Fatalf("calls = %d, want at least version and export", len(state.calls))
	}
	if got := foldedEnv(t, state.calls[1].env)["OPENCODE_DB"]; !strings.EqualFold(got, profileDB) {
		t.Errorf("export OPENCODE_DB = %q, want %q", got, profileDB)
	}
}

func TestOpenCodeCatalogExecutableKeepsShimName(t *testing.T) {
	if got := openCodeCatalogExecutable("", []string{`C:\bin\opencode.exe`}); got != `C:\bin\opencode.exe` {
		t.Errorf("native exe = %q", got)
	}
	shim := []string{`C:\node\node.exe`, `C:\npm\node_modules\opencode\bin\opencode`}
	if got := openCodeCatalogExecutable(`C:\npm\opencode.cmd`, shim); got != `C:\npm\opencode.cmd` {
		t.Errorf("shim with configured path = %q", got)
	}
	if got := openCodeCatalogExecutable("", shim); got != "opencode" {
		t.Errorf("shim found on PATH = %q, want the bare name resolved again", got)
	}
}

// setBroadDACLForTest replaces path's DACL with a protected one granting Everyone full access.
func setBroadDACLForTest(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}
