package health

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
)

type execCall struct {
	exe      string
	args     []string
	env      []string
	dir      string
	dirSeen  bool
	dirEmpty bool
}

type fakeCapture struct {
	calls []execCall
	fn    func(ctx context.Context, exe string, args []string, env []string, dir string) ([]byte, []byte, error)
}

func (f *fakeCapture) run(ctx context.Context, exe string, args, env []string, dir string) ([]byte, []byte, error) {
	c := execCall{
		exe: exe, args: append([]string(nil), args...),
		env: append([]string(nil), env...), dir: dir,
	}
	if ents, err := os.ReadDir(dir); err == nil {
		c.dirSeen, c.dirEmpty = true, len(ents) == 0
	}
	f.calls = append(f.calls, c)
	if f.fn != nil {
		return f.fn(ctx, exe, args, env, dir)
	}
	return nil, nil, nil
}

func envHas(env []string, key, value string) bool {
	return slices.Contains(env, key+"="+value)
}

func envContainsKey(env []string, key string) bool {
	return envValue(env, key) != "" || slices.ContainsFunc(env, func(kv string) bool {
		return strings.HasPrefix(kv, key+"=")
	})
}

func TestAgentProbeDispatchAndUnknownKind(t *testing.T) {
	for _, kind := range []core.AgentKind{"", core.AgentClaude, core.AgentCodex, core.AgentOpenCode} {
		p := AgentProbe(kind)
		if len(p.Checks) != 1 || p.Checks[0] != Claude || p.Run == nil {
			t.Fatalf("kind %q: probe %+v", kind, p)
		}
	}
	r := AgentProbe("bogus").Run(context.Background())[0]
	if r.Status != Failed || !r.Required || r.Check != Claude || r.Summary != "Unknown agent" || r.Detail != "bogus" {
		t.Fatalf("%+v", r)
	}
	hostile := AgentProbe(core.AgentKind("bad\nkind sk-ant-secret-value")).Run(context.Background())[0]
	if strings.ContainsAny(hostile.Detail, "\n\x1b") || strings.Contains(hostile.Detail, "sk-ant-secret-value") {
		t.Fatalf("unknown kind wasn't sanitized: %+v", hostile)
	}
}

func TestResultLabelIsSanitizedByChecker(t *testing.T) {
	p := Probe{Checks: []Check{Claude}, Run: func(context.Context) []Result {
		return []Result{{Check: Claude, Label: "Codex\x1b[31m\nCLI", Required: true, Status: OK, Summary: "fine"}}
	}}
	r := (&Checker{Probes: []Probe{p}}).Run(context.Background()).Results[0]
	if r.Label != "Codex CLI" || strings.ContainsAny(r.Label, "\n\x1b") {
		t.Fatalf("label not sanitized: %q", r.Label)
	}
}

func TestResultTitleFallsBackToCheckTitle(t *testing.T) {
	if got := (Result{Check: Claude}).Title(); got != "Claude Code" {
		t.Fatalf("got %q", got)
	}
	if got := (Result{Check: Claude, Label: "Codex CLI"}).Title(); got != "Codex CLI" {
		t.Fatalf("got %q", got)
	}
}

// A late OK result rebuilt by the Checker must keep the selected-agent label.
func TestCheckerLateOKKeepsResultLabel(t *testing.T) {
	p := Probe{Checks: []Check{Claude}, Run: func(ctx context.Context) []Result {
		<-ctx.Done()
		return []Result{{Check: Claude, Label: "Codex CLI", Required: true, Status: OK, Summary: "fine"}}
	}}
	ck := &Checker{Probes: []Probe{p}, PerProbe: 10 * time.Millisecond, Total: time.Second}
	r := ck.Run(context.Background()).Results[0]
	if r.Status != Failed || r.Label != "Codex CLI" || !strings.Contains(r.Summary, "Codex CLI") {
		t.Fatalf("%+v", r)
	}
}

func TestPreparePrivateDirKeepsInjectedMkdirTemp(t *testing.T) {
	injected := privateTestDir(t)
	tree, err := preparePrivateDir([]string{filepath.Join(t.TempDir(), "missing")}, func(string, string) (string, error) {
		return injected, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(tree.Root()) || tree.Root() != filepath.Clean(injected) {
		t.Fatalf("injected root %q, want %q", tree.Root(), injected)
	}
	sub, err := tree.Mkdir("cwd")
	if err != nil || sub != filepath.Join(injected, "cwd") {
		t.Fatalf("mkdir: %q %v", sub, err)
	}
	if err := tree.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(injected); !os.IsNotExist(err) {
		t.Fatalf("tree left behind: %v", err)
	}
}

// The injected folder is refused, before anything in it changes, when it isn't empty; the
// refused folder and what it holds are left exactly as they were.
func TestInjectedNonEmptyFolderIsRefusedUntouched(t *testing.T) {
	dir := privateTestDir(t)
	sentinel := filepath.Join(dir, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := preparePrivateDir(nil, func(string, string) (string, error) { return dir, nil })
	if !errors.Is(err, errInjectedNotEmpty) || tree != nil {
		t.Fatalf("tree %v err %v, want refusal", tree, err)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep me" {
		t.Fatalf("sentinel changed: %q %v", got, err)
	}
	after, err := os.Stat(dir)
	if err != nil || after.Mode() != before.Mode() {
		t.Fatalf("folder changed: %v -> %v (%v)", before.Mode(), after, err)
	}
}

// An empty or relative injected path is refused by the guard alone, before any file access.
func TestInjectedPathMustBeAbsolute(t *testing.T) {
	for _, dir := range []string{"", "relative", filepath.Join("a", "b")} {
		tree, err := preparePrivateDir(nil, func(string, string) (string, error) { return dir, nil })
		if !errors.Is(err, errInjectedNotAbs) || tree != nil {
			t.Fatalf("%q: tree %v err %v", dir, tree, err)
		}
	}
}

// A check that worked but left its private folder behind fails; a failure keeps its own summary
// and fix and adds every failed cleanup to its detail. The folder's path is never in the message.
func TestCleanupFailureIsReported(t *testing.T) {
	const profile = "sentinel-profile-7f3a"
	gone := &os.PathError{Op: "remove", Path: filepath.Join(os.TempDir(), profile, "x"), Err: fs.ErrPermission}
	tree := &privateTree{root: "r", remove: func() error { return gone }}
	handBack := cleanupStep{what: "hand back the login", err: errors.New("refused"), fix: "Log in again."}

	ok := withCleanup(agentResult("OpenCode", OK, "Logged in", "", ""), "OpenCode", handBack, removeStep(tree))
	if ok.Status != Failed || !ok.Required || !strings.Contains(ok.Summary, "clean up") || ok.Fix != "Log in again." {
		t.Fatalf("%+v", ok)
	}
	if !strings.Contains(ok.Detail, "hand back the login: ") || !strings.Contains(ok.Detail, "remove the private folder: ") ||
		!strings.Contains(ok.Detail, "permission denied") || strings.Contains(ok.Detail, profile) {
		t.Fatalf("both cleanups must be reported without the path: %q", ok.Detail)
	}
	if only := withCleanup(agentResult("OpenCode", OK, "Logged in", "", ""), "OpenCode", removeStep(tree)); only.Fix != cleanupFix {
		t.Fatalf("%+v", only)
	}
	bad := withCleanup(agentResult("OpenCode", Failed, "OpenCode isn't logged in", "fix", "d"), "OpenCode", removeStep(tree))
	if bad.Summary != "OpenCode isn't logged in" || bad.Fix != "fix" || !strings.HasPrefix(bad.Detail, "d; cleanup: remove the private folder: ") {
		t.Fatalf("%+v", bad)
	}
	if same := withCleanup(agentResult("OpenCode", OK, "Logged in", "", ""), "OpenCode", cleanupStep{what: "x"}); same.Status != OK {
		t.Fatalf("%+v", same)
	}
}

// Program prefixes (an npm shim's script on Windows) go before the check's own arguments and are
// never shared between calls.
func TestAgentProgramPrefixesArguments(t *testing.T) {
	var got [][]string
	run := func(_ context.Context, exe string, args, _ []string, _ string) ([]byte, []byte, error) {
		got = append(got, append([]string{exe}, args...))
		return nil, nil, nil
	}
	p := agentProgram{exe: "node", pre: []string{"cli.js"}}
	bound := p.capture(run)
	_, _, _ = bound(context.Background(), p.exe, []string{"--version"}, nil, "")
	_, _, _ = bound(context.Background(), p.exe, []string{"login", "status"}, nil, "")
	if !slices.Equal(got[0], []string{"node", "cli.js", "--version"}) || !slices.Equal(got[1], []string{"node", "cli.js", "login", "status"}) {
		t.Fatalf("%q", got)
	}
	if !slices.Equal(p.pre, []string{"cli.js"}) {
		t.Fatalf("prefix changed: %q", p.pre)
	}
}

// setEnv drops every duplicate of the key it sets. Which duplicate envValue reads is per platform
// (runner_unix_test.go, agent_windows_test.go).
func TestSetEnvReplacesEveryDuplicate(t *testing.T) {
	env := []string{"A=1", "HOME=/first", "HOME=/last"}
	out := setEnv(env, "HOME", "/x")
	if !slices.Equal(out, []string{"A=1", "HOME=/x"}) {
		t.Fatalf("setEnv %q", out)
	}
}

func TestParseVersion(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"codex-cli 0.177.4\n", "0.177.4", true},
		{"2.5.0\n", "2.5.0", true},
		{"v2.5.0\n", "2.5.0", true},
		{"opencode 2.5.0-beta.1\n", "2.5.0-beta.1", true},
		{"2.2.6.1\n", "2.2.6.1", true},
		{"no version here\n", "", false},
		{"\n", "", false},
		{"\x1b[31m0.1.0\x1b[0m\n", "", false},
	}
	for _, c := range cases {
		got, ok := parseVersion([]byte(c.in))
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got %q,%v want %q,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"2.2.6", true},
		{"2.2.5", false},
		{"2.10.0", true},
		{"2.5.0", true},
		{"2.2", false},
		{"2.2.6-beta", false},
		{"2.2.7-beta", false},
		{"2.2.7+meta", false},
		{"2.2.6.1", false},
		{"2.2.6+build", false},
		{"1.99.99", false},
		{"bogus", false},
		{"", false},
	}
	for _, c := range cases {
		if got := versionAtLeast(c.v, [3]int{2, 2, 6}); got != c.want {
			t.Errorf("%q: got %v want %v", c.v, got, c.want)
		}
	}
}
