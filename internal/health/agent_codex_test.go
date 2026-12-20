package health

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

func noLeakAny(t *testing.T, r Result, secrets []string) {
	t.Helper()
	all := r.Summary + "|" + r.Fix + "|" + r.Detail
	for _, s := range secrets {
		if s != "" && strings.Contains(all, s) {
			t.Fatalf("result leaks %q: %+v", s, r)
		}
	}
}

func TestCodexLoggedInUsesChatGPTAndIsolatedHome(t *testing.T) {
	userHome := t.TempDir()
	sourceCodex := filepath.Join(userHome, ".codex")
	if err := os.MkdirAll(sourceCodex, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceAuth := filepath.Join(sourceCodex, "auth.json")
	cred := `{"tokens":{"access_token":"secret-token-value"}}`
	if err := os.WriteFile(sourceAuth, []byte(cred), 0o600); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{
		"PATH=/usr/bin:/bin", "HOME=" + userHome,
		"OPENAI_API_KEY=sk-proj-injected-secret", "CODEX_API_KEY=sk-codex-injected",
		"CODEX_ACCESS_TOKEN=codex-access-injected", "OPENAI_BASE_URL=https://evil.invalid",
		"ANTHROPIC_API_KEY=sk-ant-injected", "AWS_SECRET_ACCESS_KEY=aws-secret",
		"CLAUDE_CODE_OAUTH_TOKEN=claude-secret-token", "CLAUDE_CONFIG_DIR=/secret/.claude",
	}
	var sawSymlink, sawPrivateHome, sawPrivateCwd bool
	var sawSecretEnv bool
	var configHome string
	fake := &fakeCapture{fn: func(ctx context.Context, exe string, args, env []string, dir string) ([]byte, []byte, error) {
		for _, bad := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL", "ANTHROPIC_API_KEY", "AWS_SECRET_ACCESS_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR"} {
			if envContainsKey(env, bad) {
				sawSecretEnv = true
			}
		}
		home := envValue(env, "HOME")
		codexHome := envValue(env, "CODEX_HOME")
		for _, key := range []string{"HOME", "CODEX_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR"} {
			v := envValue(env, key)
			if v == "" || !strings.Contains(v, "fazai-health-") || strings.HasPrefix(v, userHome) {
				t.Errorf("%s not isolated: %q", key, v)
			}
		}
		if home != userHome && codexHome != "" && codexHome != sourceCodex {
			sawPrivateHome = true
			if target, err := os.Readlink(filepath.Join(codexHome, "auth.json")); err == nil && target == sourceAuth {
				sawSymlink = true
			}
		}
		configHome = codexHome
		if ents, err := os.ReadDir(dir); err == nil && len(ents) == 0 {
			sawPrivateCwd = true
		}
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(name string) (string, error) {
			if name != "codex" {
				t.Fatalf("looked up %q", name)
			}
			return "/fake/bin/codex", nil
		},
		Env:  baseEnv,
		Exec: fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK || !r.Required || r.Check != Claude || r.Label != "Codex CLI" {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Summary, "Logged in using ChatGPT") || !strings.Contains(r.Summary, "0.177.4") {
		t.Fatalf("summary %q", r.Summary)
	}
	noLeakAny(t, r, []string{"secret-token-value", "sk-proj-injected-secret"})
	if sawSecretEnv {
		t.Fatal("provider/API key env reached Codex")
	}
	if !sawSymlink {
		t.Fatal("private CODEX_HOME/auth.json was not a symlink to the source auth file")
	}
	if !sawPrivateHome || !sawPrivateCwd {
		t.Fatalf("expected private home/cwd: home=%v cwd=%v", sawPrivateHome, sawPrivateCwd)
	}
	if len(fake.calls) != 2 {
		t.Fatalf("calls %+v", fake.calls)
	}
	if !slices.Equal(fake.calls[0].args, []string{"--version"}) {
		t.Fatalf("version args %v", fake.calls[0].args)
	}
	wantStatus := []string{"login", "status", "-c", `cli_auth_credentials_store="file"`}
	if !slices.Equal(fake.calls[1].args, wantStatus) {
		t.Fatalf("status args %v, want %v", fake.calls[1].args, wantStatus)
	}
	for _, kv := range fake.calls[0].env {
		if strings.HasPrefix(kv, "CODEX_HOME=") && envValue(fake.calls[0].env, "CODEX_HOME") != configHome {
			t.Fatalf("unexpected CODEX_HOME %q", kv)
		}
	}
	got, err := os.ReadFile(sourceAuth)
	if err != nil || string(got) != cred {
		t.Fatalf("source auth changed: %q err %v", got, err)
	}
	if _, err := os.Stat(filepath.Dir(configHome)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("private home was not removed: %v", err)
	}
}

func TestCodexNotInstalledAndNotExecutable(t *testing.T) {
	o := CodexOptions{LookPath: func(string) (string, error) { return "", &exec.Error{Name: "codex", Err: exec.ErrNotFound} }}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't installed") || !strings.Contains(r.Fix, "codex login") {
		t.Fatalf("%+v", r)
	}
	o = CodexOptions{LookPath: func(string) (string, error) {
		return "", &fs.PathError{Op: "stat", Path: "/x/codex", Err: fs.ErrPermission}
	}}
	r = checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "can't be run") {
		t.Fatalf("%+v", r)
	}
}

func TestCodexLoggedOutIsReported(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Not logged in\n"), &ExitStatusError{Code: 1}
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "isn't logged in") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Fix, "codex login") || !strings.Contains(r.Fix, "Keyring-only") {
		t.Fatalf("fix %q should mention login and unsupported keyring-only login", r.Fix)
	}
}

func TestCodexAPIKeyOnlyFailsAndNeverLeaks(t *testing.T) {
	const masked = "sk-proj-abc***ABCDE"
	const email = "someone@example.invalid"
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("API key configured - " + masked + " for " + email + "\nAuthentication is checked when you send a request.\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "OPENAI_API_KEY=sk-proj-injected-secret"},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "API key") || strings.Contains(r.Summary, "Logged in using") {
		t.Fatalf("%+v", r)
	}
	if !strings.Contains(r.Fix, "codex login") {
		t.Fatalf("fix %q", r.Fix)
	}
	noLeakAny(t, r, []string{masked, "sk-proj", email, "ABCDE", "Authentication is checked"})
}

func TestCodexOtherLoginMethodsDoNotPass(t *testing.T) {
	for _, line := range []string{
		"Logged in using access token",
		"Logged in using personal access token",
		"Logged in using Amazon Bedrock API key",
		"Logged in using Amazon Bedrock AWS access keys",
		"Logged in using workload identity\nAccount email: someone@example.invalid",
	} {
		fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte("codex-cli 0.177.4\n"), nil, nil
			}
			return nil, []byte(line + "\n"), nil
		}}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") {
			t.Errorf("%q: %+v", line, r)
		}
		noLeakAny(t, r, []string{"someone@example.invalid"})
	}
}

func TestCodexUnexpectedAnswerNeverQuotesOutput(t *testing.T) {
	const secret = "sk-ant-abcdef123456"
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return []byte("email someone@example.invalid"), []byte("Error for someone@example.invalid " + secret + "\n"), &ExitStatusError{Code: 2}
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "unexpected answer") || r.Detail != "exit status 2" {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{secret, "someone@example.invalid"})
}

func TestCodexVersionFailures(t *testing.T) {
	cases := []struct {
		name string
		out  []byte
		err  error
		want string
	}{
		{"garbage", []byte("not a version"), nil, "unexpected answer to --version"},
		{"nonzero", []byte("codex-cli 0.177.4"), &ExitStatusError{Code: 1}, "unexpected answer to --version"},
		{"incomplete", []byte("codex-cli 0.177.4"), ErrOutputIncomplete, "Can't confirm the Codex CLI version"},
	}
	for _, c := range cases {
		fake := &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
			return c.out, nil, c.err
		}}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, c.want) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestCodexTimeoutIsReported(t *testing.T) {
	fake := &fakeCapture{fn: func(ctx context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	r := checkCodex(ctx, o)
	if r.Status != Failed || !strings.Contains(r.Summary, "didn't answer in time") || !strings.Contains(r.Fix, "codex login status") {
		t.Fatalf("%+v", r)
	}
}

func TestCodexStatusWithoutFileAuthFailsClosed(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "login status didn't match the linked auth file" {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(r.Summary, "Logged in using ChatGPT") {
		t.Fatalf("unlinked ChatGPT status must not pass: %+v", r)
	}
}

func TestCodexWarningBeforeChatGPTStatus(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const secret = "sk-ant-warning-secret"
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Warning: profile alias ignored for someone@example.invalid " + secret + "\nLogged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK || !strings.Contains(r.Summary, "Logged in using ChatGPT") {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{secret, "someone@example.invalid", "Warning"})
}

func TestCodexConflictingStatusesFailClosed(t *testing.T) {
	for _, c := range []struct {
		name           string
		stdout, stderr string
	}{
		{"stderr chatgpt and api key", "", "Logged in using ChatGPT\nAPI key configured - sk-proj-abc***ABCDE\n"},
		{"stdout chatgpt and stderr not logged in", "Logged in using ChatGPT\n", "Not logged in\n"},
		{"stderr error and chatgpt", "", "Error checking login status: Permission denied\nLogged in using ChatGPT\n"},
	} {
		home := t.TempDir()
		dir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
			if slices.Equal(args, []string{"--version"}) {
				return []byte("codex-cli 0.177.4\n"), nil, nil
			}
			return []byte(c.stdout), []byte(c.stderr), nil
		}}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "conflicting login statuses" {
			t.Errorf("%s: %+v", c.name, r)
		}
		noLeakAny(t, r, []string{"sk-proj-abc", "ABCDE", "Permission denied"})
	}
}

func TestCodexVersionContractExactFloor(t *testing.T) {
	for _, c := range []struct {
		name    string
		version string
		ok      bool
		want    string
		calls   int
	}{
		{"exact floor", "0.167.1", true, "Logged in using ChatGPT", 2},
		{"stable 0.168.0", "0.168.0", true, "Logged in using ChatGPT", 2},
		{"stable 0.177.4", "0.177.4", true, "Logged in using ChatGPT", 2},
		{"stable 0.178.0", "0.178.0", true, "Logged in using ChatGPT", 2},
		{"one patch below floor", "0.167.0", false, "too old", 1},
		{"older minor", "0.166.99", false, "too old", 1},
		{"floor prerelease", "0.167.1-rc.1", false, "isn't supported", 1},
		{"floor build metadata", "0.167.1+build.1", false, "isn't supported", 1},
		{"missing patch", "0.167", false, "isn't supported", 1},
		{"newer prerelease", "0.178.0-rc.1", false, "isn't supported", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, ".codex")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(`{"tokens":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
				if slices.Equal(args, []string{"--version"}) {
					return []byte("codex-cli " + c.version + "\n"), nil, nil
				}
				return nil, []byte("Logged in using ChatGPT\n"), nil
			}}
			o := CodexOptions{
				LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
				Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
				Exec:     fake.run,
			}
			r := checkCodex(context.Background(), o)
			if c.ok {
				if r.Status != OK || !strings.Contains(r.Summary, c.want) || !strings.Contains(r.Summary, c.version) {
					t.Fatalf("version %q: got %+v, want an OK summary containing %q and the version", c.version, r, c.want)
				}
			} else {
				if r.Status != Failed || !strings.Contains(r.Summary, c.want) {
					t.Fatalf("version %q: got %+v, want a failed summary containing %q", c.version, r, c.want)
				}
				if !strings.Contains(r.Fix, "0.167.1 or newer") {
					t.Fatalf("version %q: fix %q does not name the stable floor", c.version, r.Fix)
				}
			}
			if len(fake.calls) != c.calls {
				t.Fatalf("version %q: %d calls, want %d", c.version, len(fake.calls), c.calls)
			}
		})
	}
}

func TestCodexResolvesExecutableAndAuthPathsAbsolute(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	relHome := "relhome"
	if err := os.MkdirAll(relHome, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceAuth := filepath.Join(relHome, "auth.json")
	if err := os.WriteFile(sourceAuth, []byte(`{"tokens":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotExe, gotAuthTarget string
	fake := &fakeCapture{fn: func(_ context.Context, exe string, args []string, env []string, _ string) ([]byte, []byte, error) {
		gotExe = exe
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		gotAuthTarget, _ = os.Readlink(filepath.Join(envValue(env, "CODEX_HOME"), "auth.json"))
		return nil, []byte("Logged in using ChatGPT\n"), nil
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return filepath.Join("relbin", "codex"), nil },
		Env:      []string{"PATH=/usr/bin:/bin", "CODEX_HOME=relhome"},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != OK {
		t.Fatalf("%+v", r)
	}
	wantExe, _ := filepath.Abs(filepath.Join("relbin", "codex"))
	if !filepath.IsAbs(gotExe) || gotExe != wantExe {
		t.Fatalf("exe = %q, want absolute %q", gotExe, wantExe)
	}
	wantAuth, _ := filepath.Abs(sourceAuth)
	if !filepath.IsAbs(gotAuthTarget) || gotAuthTarget != wantAuth {
		t.Fatalf("auth symlink = %q, want absolute %q", gotAuthTarget, wantAuth)
	}
}

func TestCodexSourceAuthSpecialAndPermissionErrors(t *testing.T) {
	t.Run("special file", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".codex", "auth.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		fake := &fakeCapture{}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "isn't a regular file") {
			t.Fatalf("%+v", r)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("must fail before running codex: %+v", fake.calls)
		}
	})
	t.Run("permission", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("permission checks don't fail as root")
		}
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(codexDir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(codexDir, 0o700) })
		fake := &fakeCapture{}
		o := CodexOptions{
			LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
			Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + home},
			Exec:     fake.run,
		}
		r := checkCodex(context.Background(), o)
		if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't read Codex login state") {
			t.Fatalf("%+v", r)
		}
		if len(fake.calls) != 0 {
			t.Fatalf("permission error must not fall through to logged out: %+v", fake.calls)
		}
	})
}

func TestCodexAuthLinkFailureIsReported(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	sourceAuth := filepath.Join(home, ".codex", "auth.json")
	if err := os.WriteFile(sourceAuth, []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "codex", "auth.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	fake := &fakeCapture{}
	o := CodexOptions{
		LookPath:  func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:       []string{"PATH=/usr/bin:/bin", "HOME=" + home},
		Exec:      fake.run,
		MkdirTemp: func(string, string) (string, error) { return root, nil },
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't prepare a folder") {
		t.Fatalf("%+v", r)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("symlink failure must stop before running codex: %+v", fake.calls)
	}
	if got, err := os.ReadFile(sourceAuth); err != nil || string(got) != "unchanged" {
		t.Fatalf("source auth changed: %q err %v", got, err)
	}
}

func TestCodexStatusPermissionErrorIsReported(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Error checking login status: Permission denied for secret\n"), &ExitStatusError{Code: 1}
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't read Codex login state") {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{"secret", "Permission denied"})
}

func TestCodexIncompleteStatusAndFailedKill(t *testing.T) {
	fake := &fakeCapture{fn: func(_ context.Context, _ string, args []string, _ []string, _ string) ([]byte, []byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("codex-cli 0.177.4\n"), nil, nil
		}
		return nil, []byte("Logged in using ChatGPT\n"), ErrOutputIncomplete
	}}
	o := CodexOptions{
		LookPath: func(string) (string, error) { return "/fake/bin/codex", nil },
		Env:      []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()},
		Exec:     fake.run,
	}
	r := checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Can't confirm") || r.Detail != "its answer was incomplete" {
		t.Fatalf("%+v", r)
	}
	noLeakAny(t, r, []string{"Logged in using ChatGPT"})

	killErr := errors.Join(context.DeadlineExceeded, &tools.GroupKillError{Err: errors.New("operation not permitted")})
	fake2 := &fakeCapture{fn: func(context.Context, string, []string, []string, string) ([]byte, []byte, error) {
		return []byte("codex-cli 0.177.4"), nil, killErr
	}}
	o.Exec = fake2.run
	r = checkCodex(context.Background(), o)
	if r.Status != Failed || !strings.Contains(r.Summary, "Couldn't stop") {
		t.Fatalf("%+v", r)
	}
}
