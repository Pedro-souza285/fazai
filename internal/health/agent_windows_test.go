package health

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/nathabonfim59/fazai/internal/agent"
	"github.com/nathabonfim59/fazai/internal/tools"
	"github.com/nathabonfim59/fazai/internal/winsys"
)

// These tests start real Windows processes: they run on Windows CI, never on the laptop. The
// test binary doubles as every fake agent CLI. A link (or copy) named claude.exe, codex.exe or opencode.exe
// sits in a private folder next to a "<exe>.role" file; started with a role file, the binary
// plays that role once and exits, never the tests. The role travels in a file, not in the
// environment, because the checks pass the CLI a strictly sanitized environment. Every role ends
// on its own within fakeLife, and every run is bound by the probe's deadline.
const fakeLife = 60 * time.Second

func TestMain(m *testing.M) {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "health tests: can't find the test binary:", err)
		os.Exit(2)
	}
	// A binary installed under an agent's name is always a fake: without a readable role it exits
	// at once, never running the suite (which would start more fakes).
	switch strings.ToLower(filepath.Base(exe)) {
	case "claude.exe", "codex.exe", "opencode.exe":
		role, err := os.ReadFile(exe + ".role")
		if err != nil {
			fmt.Fprintln(os.Stderr, "fake agent: no role:", err)
			os.Exit(2)
		}
		os.Exit(runFakeAgent(exe, strings.TrimSpace(string(role))))
	}
	os.Exit(m.Run())
}

// Fabricated account data the fakes print; none of it may reach a Result.
var fakeAccount = []string{"someone@example.invalid", "Example Org", "cred-id-secret", "secret-label", "refresh-secret"}

// seenRun is what one fake run received.
type seenRun struct {
	Args []string `json:"args"`
	Env  []string `json:"env"`
	Dir  string   `json:"dir"`
}

func runFakeAgent(exe, role string) int {
	args := os.Args[1:]
	if err := recordRun(exe, args); err != nil {
		// A run the test can't see proves nothing: fail instead of answering.
		fmt.Fprintln(os.Stderr, "fake agent:", err)
		return 9
	}
	version := len(args) == 1 && args[0] == "--version"
	switch role {
	case "sleep":
		time.Sleep(fakeLife)
		return 0
	case "claude-ok":
		fmt.Print(`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"someone@example.invalid","orgName":"Example Org","subscriptionType":"max"}`)
		return 0
	case "claude-out":
		fmt.Print(`{"loggedIn":false}`)
		return 1
	case "codex-ok", "codex-out":
		if version {
			fmt.Println("codex-cli " + agent.CodexMinimumVersion)
			return 0
		}
		if role == "codex-out" {
			fmt.Fprintln(os.Stderr, "Not logged in")
			return 1
		}
		// Codex refreshes its login in CODEX_HOME while it runs; the check must hand it back.
		if home := os.Getenv("CODEX_HOME"); home != "" {
			if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"tokens":{"refresh_token":"refresh-secret-2"}}`), 0o600); err != nil {
				return 9
			}
		}
		fmt.Fprintln(os.Stderr, "Logged in using ChatGPT")
		return 0
	case "codex-old":
		fmt.Println("codex-cli 0.0.1")
		return 0
	case "opencode-ok":
		if version {
			fmt.Println("2.2.6")
			return 0
		}
		fmt.Print(`[{"id":"provider","name":"Provider","connections":[{"type":"credential","id":"cred-id-secret","label":"secret-label","method":"oauth"}]}]`)
		return 0
	}
	return 2
}

// recordRun appends what this run received to "<exe>.seen", one JSON line per run.
func recordRun(exe string, args []string) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	b, err := json.Marshal(seenRun{Args: args, Env: os.Environ(), Dir: dir})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(exe+".seen", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// privateFixture is a folder only the test user can reach: TEMP may carry broad inherited ACLs.
func privateFixture(t *testing.T, name string) string {
	t.Helper()
	dir, err := winsys.MkdirPrivate(t.TempDir(), name)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeAgent installs the test binary as dir\name.exe playing role, and returns its path.
func fakeAgent(t *testing.T, dir, name, role string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, name+".exe")
	// A hard link shares the test binary's content: only the sidecar files may be written.
	if err := os.Link(self, exe); err != nil {
		if err := copyBinary(self, exe); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(exe+".role", []byte(role), 0o600); err != nil {
		t.Fatal(err)
	}
	return exe
}

// copyBinary is the fallback where linking fails (TEMP on another volume). It never overwrites.
func copyBinary(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// warmFake runs a fake once, untimed: the first start of a new executable can be slow enough
// (antivirus scan, cold cache) to use up a timed probe before the child runs its role. It then
// puts back role and drops the warm run's record.
func warmFake(t *testing.T, exe, role string) {
	t.Helper()
	// An unknown role records the run and exits at once.
	if err := os.WriteFile(exe+".role", []byte("warm"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), fakeLife)
	defer cancel()
	var exit *exec.ExitError
	if err := exec.CommandContext(ctx, exe).Run(); !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("warm run of the fake: %v", err)
	}
	if err := os.WriteFile(exe+".role", []byte(role), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(exe + ".seen"); err != nil {
		t.Fatal(err)
	}
}

func seenRuns(t *testing.T, exe string) []seenRun {
	t.Helper()
	data, err := os.ReadFile(exe + ".seen")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []seenRun
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var r seenRun
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// strictEnv is a base environment holding only the fake's PATH, a test-owned LOCALAPPDATA and
// USERPROFILE, plus credentials and secrets that must never reach a CLI.
func strictEnv(t *testing.T, bin, profile string) []string {
	t.Helper()
	env := []string{
		"PATH=" + bin,
		"LOCALAPPDATA=" + privateFixture(t, "local"),
		"USERPROFILE=" + profile,
		"OPENAI_API_KEY=sk-openai-injected",
		"ANTHROPIC_API_KEY=sk-ant-injected",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
		"SECRET_TOKEN=secret-token",
	}
	if root := os.Getenv("SystemRoot"); root != "" {
		env = append(env, "SystemRoot="+root)
	}
	return env
}

var injectedSecrets = []string{"sk-openai-injected", "sk-ant-injected", "aws-secret", "secret-token", "claude-secret-token"}

func noSecretsIn(t *testing.T, env []string, extra ...string) {
	t.Helper()
	all := strings.Join(env, "\n")
	for _, s := range append(slices.Clone(injectedSecrets), extra...) {
		if strings.Contains(all, s) {
			t.Fatalf("secret %q reached the CLI:\n%s", s, all)
		}
	}
}

func noAccountIn(t *testing.T, r Result, extra ...string) {
	t.Helper()
	all := r.Summary + "|" + r.Fix + "|" + r.Detail
	for _, s := range append(append(slices.Clone(fakeAccount), injectedSecrets...), extra...) {
		if strings.Contains(all, s) {
			t.Fatalf("result leaks %q: %+v", s, r)
		}
	}
}

// privateTestDir is a folder a test may inject as a private tree.
func privateTestDir(t *testing.T) string { return privateFixture(t, "p") }

// testMkdirTemp is the MkdirTemp seam for fakes that have no *testing.T: a fresh private folder
// under TEMP, which the check removes.
func testMkdirTemp(string, string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return winsys.MkdirPrivate(os.TempDir(), "fazai-health-test-"+hex.EncodeToString(b[:]))
}

// setDACL replaces path's DACL with sddl, protected from inheritance.
func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	runtime.KeepAlive(sd)
	if err != nil {
		t.Fatalf("set DACL: %v", err)
	}
}

// sentinel stands for the user's profile folder; no Result may contain it.
const sentinel = `C:\Users\sentinel-profile-7f3a`

func noSentinel(t *testing.T, r Result) {
	t.Helper()
	if all := r.Summary + "|" + r.Fix + "|" + r.Detail; strings.Contains(all, "sentinel-profile") || strings.Contains(all, `\`) {
		t.Fatalf("path in result: %+v", r)
	}
}

// Windows details are fixed phrases: a path, SID or DACL inside any error, wrapped or joined, is
// never echoed, and every joined cause is reported by its class.
func TestWindowsErrDetailIsFixedPhrases(t *testing.T) {
	cases := []struct {
		err  error
		want []string
	}{
		{&os.PathError{Op: "remove", Path: sentinel + `\x`, Err: windows.ERROR_SHARING_VIOLATION}, []string{"in use by another program"}},
		{fmt.Errorf("agent: Codex login file %s must be private (owner S-1-5-21-1 D:(A;;FA;;;WD)): %w", sentinel, winsys.ErrNotPrivate), []string{"not private to this user"}},
		{fmt.Errorf("resolve agent %s\\claude.cmd: %w", sentinel, winsys.ErrUnsupportedShim), []string{"unsupported launcher"}},
		{fmt.Errorf("agent: remove private directory %s: %w", sentinel, errors.Join(
			&os.PathError{Op: "unlink", Path: sentinel + `\a`, Err: windows.ERROR_ACCESS_DENIED},
			fmt.Errorf("verify %s: %w", sentinel, winsys.ErrReparse))), []string{"permission denied", "is a link or junction"}},
		{errors.New("agent: something about " + sentinel), []string{"failed"}},
	}
	for _, c := range cases {
		got := errDetail(c.err)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%v: detail %q lacks %q", c.err, got, w)
			}
		}
		if strings.Contains(got, "sentinel") || strings.Contains(got, `\`) || strings.Contains(got, "S-1-") {
			t.Errorf("detail %q echoes the error", got)
		}
	}
}

// Both Codex cleanups failing are both reported, by class, with the login's fix kept.
func TestWindowsCodexBothCleanupsFail(t *testing.T) {
	handBack := cleanupStep{what: "hand back the Codex login", fix: "Run codex login status in a terminal; if Codex asks you to log in, run codex login.",
		err: fmt.Errorf("agent: couldn't save the refreshed Codex login %s: %w", sentinel+`\.codex\auth.json`, winsys.ErrConflict)}
	tree := &privateTree{root: sentinel, remove: func() error {
		return fmt.Errorf("remove private directory %s: %w", sentinel, errors.Join(windows.ERROR_SHARING_VIOLATION, fs.ErrPermission))
	}}
	r := withCleanup(agentResult("Codex CLI", OK, "Logged in using ChatGPT (codex 1.0.0)", "", ""), "Codex CLI", handBack, removeStep(tree))
	if r.Status != Failed || !strings.Contains(r.Fix, "codex login") {
		t.Fatalf("%+v", r)
	}
	for _, w := range []string{"hand back the Codex login: changed while it was being replaced", "remove the private folder: in use by another program; permission denied"} {
		if !strings.Contains(r.Detail, w) {
			t.Fatalf("detail %q lacks %q", r.Detail, w)
		}
	}
	noSentinel(t, r)
}

// The MkdirTemp seam can't point the Codex login copy at a folder others can read: a broad
// injected folder is refused before anything is copied or run.
func TestWindowsInjectedBroadFolderIsRefused(t *testing.T) {
	bin := privateFixture(t, "bin")
	exe := fakeAgent(t, bin, "codex", "codex-ok")
	profile := privateFixture(t, "profile")
	codexSource(t, profile, []byte(`{"tokens":{"refresh_token":"refresh-secret-1"}}`))
	sid, err := winsys.CurrentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	broad := filepath.Join(t.TempDir(), "broad")
	if err := os.Mkdir(broad, 0o700); err != nil {
		t.Fatal(err)
	}
	setDACL(t, broad, "D:P(A;OICI;FA;;;"+sid.String()+")(A;OICI;FR;;;WD)")
	r := checkCodex(context.Background(), CodexOptions{Env: strictEnv(t, bin, profile),
		MkdirTemp: func(string, string) (string, error) { return broad, nil }})
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't prepare a folder") || r.Detail != "not private to this user" {
		t.Fatalf("%+v", r)
	}
	if runs := seenRuns(t, exe); len(runs) != 0 {
		t.Fatalf("codex ran in a broad folder: %+v", runs)
	}
	ents, err := os.ReadDir(broad)
	if err != nil || len(ents) != 0 {
		t.Fatalf("something was written to the broad folder: %v %v", ents, err)
	}
}

// injectedRoot is the MkdirTemp seam backed by a private fixture.
func injectedRoot(t *testing.T) func(string, string) (string, error) {
	return func(string, string) (string, error) { return privateFixture(t, "health"), nil }
}

// The production path: the CLI is found in the check's own PATH, started through the shared
// runner with a strict environment in an empty private folder under LOCALAPPDATA, and the folder
// is gone afterwards.
func TestWindowsClaudeFakeExecutableLoggedIn(t *testing.T) {
	bin := privateFixture(t, "bin")
	exe := fakeAgent(t, bin, "claude", "claude-ok")
	env := strictEnv(t, bin, privateFixture(t, "profile"))
	r := checkClaude(context.Background(), ClaudeOptions{Env: env})
	if r.Status != OK || r.Summary != "Logged in with a Claude subscription (max)" || r.Label != "" {
		t.Fatalf("%+v", r)
	}
	noAccountIn(t, r)
	runs := seenRuns(t, exe)
	if len(runs) != 1 || !slices.Equal(runs[0].Args, []string{"auth", "status"}) {
		t.Fatalf("runs %+v", runs)
	}
	noSecretsIn(t, runs[0].Env)
	local := envValue(env, "LOCALAPPDATA")
	if !strings.HasPrefix(strings.ToLower(runs[0].Dir), strings.ToLower(local)) {
		t.Fatalf("cwd %q is not under the private LOCALAPPDATA %q", runs[0].Dir, local)
	}
	if _, err := os.Stat(runs[0].Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("private folder left behind: %v", err)
	}
}

func TestWindowsClaudeFakeExecutableLoggedOut(t *testing.T) {
	bin := privateFixture(t, "bin")
	fakeAgent(t, bin, "claude", "claude-out")
	r := checkClaude(context.Background(), ClaudeOptions{Env: strictEnv(t, bin, privateFixture(t, "profile")), MkdirTemp: injectedRoot(t)})
	if r.Status != Failed || r.Summary != "Claude Code isn't logged in" {
		t.Fatalf("%+v", r)
	}
}

func TestWindowsAgentsMissingFromPATH(t *testing.T) {
	bin := privateFixture(t, "empty-bin")
	env := strictEnv(t, bin, privateFixture(t, "profile"))
	for _, c := range []struct {
		r    Result
		want string
	}{
		{checkClaude(context.Background(), ClaudeOptions{Env: env}), "Claude Code isn't installed"},
		{checkOpenCode(context.Background(), OpenCodeOptions{Env: env}), "OpenCode isn't installed"},
		{checkCodex(context.Background(), CodexOptions{Env: env}), "Codex CLI isn't installed"},
	} {
		if c.r.Status != Failed || c.r.Summary != c.want || c.r.Detail != "not found" {
			t.Fatalf("%+v", c.r)
		}
	}
}

// A .cmd launcher that is not an npm cmd-shim is refused before anything runs: fazai never hands
// a launcher to cmd.exe.
func TestWindowsUnsupportedLauncherIsNamed(t *testing.T) {
	bin := privateFixture(t, "bin")
	if err := os.WriteFile(filepath.Join(bin, "claude.cmd"), []byte("@echo off\r\necho hi %*\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := checkClaude(context.Background(), ClaudeOptions{Env: strictEnv(t, bin, privateFixture(t, "profile")), MkdirTemp: injectedRoot(t)})
	if r.Status != Failed || !strings.Contains(r.Summary, "launcher fazai can't start") || strings.Contains(r.Fix, bin) {
		t.Fatalf("%+v", r)
	}
}

// A CLI that never answers is stopped at the probe's deadline: the job ends it and the check
// returns promptly with a timeout, never a pass.
func TestWindowsAgentTimeoutStopsTheProcess(t *testing.T) {
	bin := privateFixture(t, "bin")
	exe := fakeAgent(t, bin, "claude", "sleep")
	warmFake(t, exe, "sleep")
	// Long enough for a cold Windows CI runner to start the fake, far below its own
	// fakeLife, so only the probe's deadline can end it.
	const deadline = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	defer cancel()
	start := time.Now()
	r := checkClaude(ctx, ClaudeOptions{Env: strictEnv(t, bin, privateFixture(t, "profile")), MkdirTemp: injectedRoot(t)})
	elapsed := time.Since(start)
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't answer in time") {
		t.Fatalf("%+v", r)
	}
	runs := seenRuns(t, exe)
	if len(runs) != 1 || !slices.Equal(runs[0].Args, []string{"auth", "status"}) {
		t.Fatalf("the sleeping child never ran: %+v", runs)
	}
	if elapsed < deadline || elapsed > deadline+10*time.Second {
		t.Fatalf("took %v, want the %v deadline then a prompt stop", elapsed, deadline)
	}
}

// codexSource writes a private login the way `codex login` leaves it under USERPROFILE\.codex.
func codexSource(t *testing.T, profile string, data []byte) string {
	t.Helper()
	home, err := winsys.MkdirPrivate(profile, ".codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := winsys.WritePrivateFile(home, "auth.json", data); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(home, "auth.json")
}

// The Codex check sees a private copy of the login, never the user's Codex home, and a login
// Codex refreshed during the check is written back to the user's file before the copy is removed.
func TestWindowsCodexRefreshedLoginIsHandedBack(t *testing.T) {
	bin := privateFixture(t, "bin")
	exe := fakeAgent(t, bin, "codex", "codex-ok")
	profile := privateFixture(t, "profile")
	src := codexSource(t, profile, []byte(`{"tokens":{"refresh_token":"refresh-secret-1"}}`))
	env := append(strictEnv(t, bin, profile), "CLAUDE_CODE_OAUTH_TOKEN=claude-secret-token")
	r := checkCodex(context.Background(), CodexOptions{Env: env, MkdirTemp: injectedRoot(t)})
	if r.Status != OK || !strings.Contains(r.Summary, "Logged in using ChatGPT") {
		t.Fatalf("%+v", r)
	}
	noAccountIn(t, r)
	got, err := os.ReadFile(src)
	if err != nil || !bytes.Contains(got, []byte("refresh-secret-2")) {
		t.Fatalf("refreshed login not handed back: %q %v", got, err)
	}
	runs := seenRuns(t, exe)
	if len(runs) != 2 || !slices.Equal(runs[0].Args, []string{"--version"}) ||
		!slices.Equal(runs[1].Args, []string{"login", "status", "-c", `cli_auth_credentials_store="file"`}) {
		t.Fatalf("runs %+v", runs)
	}
	for _, run := range runs {
		noSecretsIn(t, run.Env)
		codexHome := envValue(run.Env, "CODEX_HOME")
		if codexHome == "" || strings.EqualFold(filepath.Clean(codexHome), filepath.Dir(src)) {
			t.Fatalf("CODEX_HOME %q is not private", codexHome)
		}
		if _, err := os.Stat(codexHome); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("private Codex home left behind: %v", err)
		}
	}
}

// While a Codex process may still be running, a refreshed login is neither handed back nor
// removed; after any other failed stop it still is.
func TestWindowsCodexNotDrainedKeepsLoginCopy(t *testing.T) {
	const before, after = `{"tokens":{"refresh_token":"refresh-secret-1"}}`, `{"tokens":{"refresh_token":"refresh-secret-2"}}`
	notDrained := &tools.GroupKillError{Err: fmt.Errorf("end the processes of %s: %w", sentinel, winsys.ErrJobNotDrained)}
	killFailed := &tools.GroupKillError{Err: windows.ERROR_ACCESS_DENIED}
	for _, tc := range []struct {
		name   string
		failOn string // first argument of the command that fails
		err    error
		kept   bool
	}{
		{"version not drained", "--version", notDrained, true},
		{"status not drained", "login", notDrained, true},
		{"version kill failure", "--version", killFailed, false},
		{"status kill failure", "login", killFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := privateFixture(t, "profile")
			src := codexSource(t, profile, []byte(before))
			root := privateFixture(t, "health")
			copied := filepath.Join(root, "codex", "auth.json")
			fake := &fakeCapture{fn: func(_ context.Context, _ string, args, _ []string, _ string) ([]byte, []byte, error) {
				if len(args) == 0 {
					t.Error("codex was run without arguments")
					return nil, nil, errors.New("no arguments")
				}
				if args[0] != tc.failOn {
					return []byte("codex-cli " + agent.CodexMinimumVersion + "\n"), nil, nil
				}
				if err := os.WriteFile(copied, []byte(after), 0o600); err != nil {
					t.Errorf("refresh the login copy: %v", err)
				}
				return nil, nil, tc.err
			}}
			r := checkCodex(context.Background(), CodexOptions{
				LookPath:  func(string) (string, error) { return `C:\fake\codex.exe`, nil },
				Env:       strictEnv(t, privateFixture(t, "bin"), profile),
				Exec:      fake.run,
				MkdirTemp: func(string, string) (string, error) { return root, nil },
			})
			if r.Status != Failed || strings.Contains(r.Detail, "Private files were kept") != tc.kept {
				t.Fatalf("%+v", r)
			}
			noSentinel(t, r)
			noAccountIn(t, r, "refresh-secret")
			want := after
			if tc.kept {
				want = before
			}
			if got, err := os.ReadFile(src); err != nil || string(got) != want {
				t.Errorf("user's login file is not as expected (handed back should be %v): read error %v", !tc.kept, err)
			}
			got, err := os.ReadFile(copied)
			if tc.kept && (err != nil || string(got) != after) {
				t.Errorf("login copy not kept unchanged: read error %v", err)
			}
			if !tc.kept && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("login copy left behind: %v", err)
			}
		})
	}
}

func TestWindowsCodexNotLoggedIn(t *testing.T) {
	bin := privateFixture(t, "bin")
	fakeAgent(t, bin, "codex", "codex-out")
	r := checkCodex(context.Background(), CodexOptions{Env: strictEnv(t, bin, privateFixture(t, "profile")), MkdirTemp: injectedRoot(t)})
	if r.Status != Failed || r.Summary != "Codex isn't logged in" || !strings.Contains(r.Fix, "Keyring-only") {
		t.Fatalf("%+v", r)
	}
}

func TestWindowsCodexTooOld(t *testing.T) {
	bin := privateFixture(t, "bin")
	exe := fakeAgent(t, bin, "codex", "codex-old")
	profile := privateFixture(t, "profile")
	src := codexSource(t, profile, []byte(`{"tokens":{"refresh_token":"refresh-secret-1"}}`))
	r := checkCodex(context.Background(), CodexOptions{Env: strictEnv(t, bin, profile), MkdirTemp: injectedRoot(t)})
	if r.Status != Failed || r.Summary != "Codex CLI is too old" || r.Detail != "found 0.0.1" {
		t.Fatalf("%+v", r)
	}
	if runs := seenRuns(t, exe); len(runs) != 1 {
		t.Fatalf("login status must not run on an old CLI: %+v", runs)
	}
	if got, err := os.ReadFile(src); err != nil || !bytes.Contains(got, []byte("refresh-secret-1")) {
		t.Fatalf("unchanged login was rewritten: %q %v", got, err)
	}
}

// Codex refuses a login other accounts can read; the check says so without naming the file.
func TestCodexAuthFailuresNeverNamePaths(t *testing.T) {
	path := `C:\Users\someone\.codex\auth.json`
	cases := []struct {
		err     error
		summary string
	}{
		{fmt.Errorf("agent: Codex login file %s must be private: %w", path, winsys.ErrNotPrivate), "can be read by other accounts"},
		{fmt.Errorf("agent: Codex login %s: %w", path, winsys.ErrReparse), "isn't a regular file"},
		{fmt.Errorf("agent: cannot access Codex login %s: %w", path, os.ErrPermission), "Couldn't read Codex login state"},
		{fmt.Errorf("agent: Codex login file %s isn't valid (not JSON). Run codex login.", path), "isn't valid"},
		{fmt.Errorf("agent: copy Codex login into private home %s: boom", path), "Couldn't read Codex login state"},
	}
	for _, c := range cases {
		r := codexAuthFailure("Codex CLI", c.err)
		if r.Status != Failed || !strings.Contains(r.Summary, c.summary) {
			t.Fatalf("%v: %+v", c.err, r)
		}
		if all := r.Summary + r.Fix + r.Detail; strings.Contains(all, "someone") || strings.Contains(all, `\`) {
			t.Fatalf("path in result: %+v", r)
		}
	}
}

// OpenCode runs with every profile folder moved into the private tree and its source database
// consulted in place.
func TestWindowsOpenCodeStoredLogin(t *testing.T) {
	bin := privateFixture(t, "bin")
	exe := fakeAgent(t, bin, "opencode", "opencode-ok")
	profile := privateFixture(t, "profile")
	data := privateFixture(t, "data")
	db := filepath.Join(data, "opencode.db")
	if err := os.WriteFile(db, []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := append(strictEnv(t, bin, profile), "OPENCODE_DB="+db, "CLAUDE_CODE_OAUTH_TOKEN=claude-secret-token")
	r := checkOpenCode(context.Background(), OpenCodeOptions{Env: env, MkdirTemp: injectedRoot(t)})
	if r.Status != OK || r.Summary != "Logged in to OpenCode (2.2.6)" {
		t.Fatalf("%+v", r)
	}
	noAccountIn(t, r)
	runs := seenRuns(t, exe)
	if len(runs) != 2 {
		t.Fatalf("runs %+v", runs)
	}
	for _, run := range runs {
		noSecretsIn(t, run.Env)
		if got := envValue(run.Env, "OPENCODE_DB"); !strings.EqualFold(got, db) {
			t.Fatalf("OPENCODE_DB %q, want the source %q", got, db)
		}
		for _, key := range []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "XDG_DATA_HOME"} {
			v := envValue(run.Env, key)
			if v == "" || strings.EqualFold(v, profile) || !strings.HasPrefix(strings.ToLower(v), strings.ToLower(filepath.Dir(run.Dir))) {
				t.Fatalf("%s=%q is not in the private tree (cwd %q)", key, v, run.Dir)
			}
		}
	}
}

func TestWindowsEnvKeysIgnoreCase(t *testing.T) {
	env := []string{"Path=C:\\a", "PATH=C:\\b", "=C:=C:\\"}
	if got := envValue(env, "path"); got != `C:\b` {
		t.Fatalf("envValue %q", got)
	}
	if got := envValue(env, "C:"); got != "" {
		t.Fatalf("per-drive entry matched: %q", got)
	}
	out := setEnv(env, "PATH", `C:\c`)
	if !slices.Equal(out, []string{"=C:=C:\\", `PATH=C:\c`}) {
		t.Fatalf("setEnv %q", out)
	}
}
