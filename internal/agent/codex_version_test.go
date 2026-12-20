package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/tools"
)

func TestCodexVersionSupported(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{CodexMinimumVersion, true},
		{"0.177.5", true},
		{"0.178.0", true},
		{"1.0.0", true},
		{"0.177.3", false},
		{"0.167.1", false},
		{"0.177.4-beta.1", false},
		{"0.177.4+build", false},
		{"0.177.4.1", false},
		{"0.177", false},
		{"v0.177.4", false},
		{"", false},
		{"bogus", false},
	}
	for _, tc := range cases {
		t.Run(tc.version, func(t *testing.T) {
			if got := CodexVersionSupported(tc.version); got != tc.want {
				t.Fatalf("CodexVersionSupported(%q) = %v, want %v", tc.version, got, tc.want)
			}
		})
	}
}

func TestParseCodexVersion(t *testing.T) {
	longVersion := "0." + strings.Repeat("1", 45) + ".0"
	cases := []struct {
		name   string
		stdout []byte
		stderr []byte
		want   string
		ok     bool
	}{
		{"codex output", []byte("codex-cli 0.177.4\n"), nil, "0.177.4", true},
		{"bare output is not branded", []byte("0.177.4\n"), nil, "", false},
		{"unbranded mise shim version", []byte("mise 0.177.4\n"), nil, "", false},
		{"unbranded node shim version", []byte("node v0.177.4\n"), nil, "", false},
		{"v prefix is not exact output", []byte("codex-cli v0.177.4\n"), nil, "", false},
		{"stderr fallback", nil, []byte("codex-cli 0.177.4\n"), "0.177.4", true},
		{"prerelease token", []byte("codex-cli 0.177.4-beta.1\n"), nil, "0.177.4-beta.1", true},
		{"unbranded repeated token ignored", []byte("codex-cli 0.177.4\nversion 0.177.4\n"), nil, "0.177.4", true},
		{"unbranded stderr warning ignored", []byte("codex-cli 0.177.4\n"), []byte("mise 0.167.1\n"), "0.177.4", true},
		{"conflicting branded streams", []byte("codex-cli 0.177.4\n"), []byte("codex-cli 0.167.1\n"), "", false},
		{"conflicting branded stdout lines", []byte("codex-cli 0.177.4\ncodex-cli 0.178.0\n"), nil, "", false},
		{"same branded line repeated", []byte("codex-cli 0.177.4\ncodex-cli 0.177.4\n"), nil, "0.177.4", true},
		{"branded line with extra text", []byte("codex-cli 0.177.4 extra\n"), nil, "", false},
		{"branded line with leading space", []byte(" codex-cli 0.177.4\n"), nil, "", false},
		{"branded line with repeated space", []byte("codex-cli  0.177.4\n"), nil, "", false},
		{"branded line with trailing space", []byte("codex-cli 0.177.4 \n"), nil, "", false},
		{"version substring is not exact line", []byte("using codex-cli 0.177.4\n"), nil, "", false},
		{"no version", []byte("not a version\n"), nil, "", false},
		{"ansi hidden", []byte("\x1b[31mcodex-cli 0.177.4\x1b[0m\n"), nil, "", false},
		{"long token", []byte("codex-cli " + longVersion + "\n"), nil, "", false},
		{"empty", nil, nil, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseCodexVersion(tc.stdout, tc.stderr)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("ParseCodexVersion(%q, %q) = %q, %v; want %q, %v", tc.stdout, tc.stderr, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestCodexInitializeUserAgentVersion(t *testing.T) {
	cases := []struct {
		name      string
		userAgent string
		want      string
		ok        bool
	}{
		{"exact runtime shape", "fazai/0.177.4 (Linux 6.0; x86_64) fake-terminal (fazai; dev)", "0.177.4", true},
		{"older runtime shape", "fazai/0.167.1 (Linux 6.0; x86_64) fake-terminal (fazai; dev)", "0.167.1", true},
		{"wrong originator", "codex/0.167.1 (Linux 6.0; x86_64) fake-terminal", "", false},
		{"missing product token", "fazai (Linux 6.0; x86_64) fake-terminal", "", false},
		{"missing runtime details", "fazai/0.167.1", "", false},
		{"suffix version is not runtime", "fazai/dev (Linux 6.0; x86_64) fake-terminal (fazai; 0.167.1)", "", false},
		{"control characters", "fazai/0.167.1\x1b (Linux 6.0; x86_64) fake-terminal", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := codexInitializeUserAgentVersion(tc.userAgent)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("codexInitializeUserAgentVersion(%q) = %q, %v; want %q, %v", tc.userAgent, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestCodexIsolatedEnvUsesRuntimeOverrideDirs(t *testing.T) {
	root := filepath.Join(string(filepath.Separator), "memory", "fazai-codex-test")
	base := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/user",
		"LANG=C.UTF-8",
		"XDG_CONFIG_HOME=/home/user/.config",
		"XDG_DATA_HOME=/home/user/.local/share",
		"XDG_STATE_HOME=/home/user/.local/state",
		"XDG_CACHE_HOME=/home/user/.cache",
		"XDG_RUNTIME_DIR=/run/user/1000",
		"TMPDIR=/tmp/user",
		"CODEX_HOME=/home/user/.codex",
		"CODEX_SQLITE_HOME=/home/user/sqlite",
		"OPENAI_API_KEY=secret",
		"CLAUDE_CODE_OAUTH_TOKEN=secret",
		"FAZAI_MCP_SESSION=secret",
		"malformed",
	}
	got := CodexIsolatedEnv(base, root)
	want := []string{
		"CODEX_HOME=" + filepath.Join(root, "codex"),
		"HOME=" + filepath.Join(root, "home"),
		"LANG=C.UTF-8",
		"PATH=/usr/bin:/bin",
		"TMPDIR=" + filepath.Join(root, "tmp"),
		"XDG_CACHE_HOME=" + filepath.Join(root, "cache"),
		"XDG_CONFIG_HOME=" + filepath.Join(root, "config"),
		"XDG_DATA_HOME=" + filepath.Join(root, "data"),
		"XDG_RUNTIME_DIR=" + filepath.Join(root, "runtime"),
		"XDG_STATE_HOME=" + filepath.Join(root, "state"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CodexIsolatedEnv = %v, want exactly %v", got, want)
	}
	env := parseEnv(t, got)
	for key, dir := range map[string]string{
		"HOME":            "home",
		"XDG_CONFIG_HOME": "config",
		"XDG_DATA_HOME":   "data",
		"XDG_STATE_HOME":  "state",
		"XDG_CACHE_HOME":  "cache",
		"XDG_RUNTIME_DIR": "runtime",
		"TMPDIR":          "tmp",
		"CODEX_HOME":      "codex",
	} {
		if env[key] != filepath.Join(root, dir) {
			t.Errorf("%s = %q, want %q", key, env[key], filepath.Join(root, dir))
		}
	}
	for key := range env {
		if strings.HasPrefix(key, "CODEX_") && key != "CODEX_HOME" {
			t.Errorf("environment kept provider override %q", key)
		}
		if strings.Contains(env[key], "secret") {
			t.Errorf("environment value for %s kept a secret", key)
		}
	}
}

func TestResolveCodexExecutable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	got, err := ResolveCodexExecutable("")
	if err != nil || got != exe {
		t.Fatalf("default lookup = %q, %v; want %q", got, err, exe)
	}
	got, err = ResolveCodexExecutable(exe)
	if err != nil || got != exe {
		t.Fatalf("explicit lookup = %q, %v; want %q", got, err, exe)
	}
	if _, err := ResolveCodexExecutable("missing-codex-for-test"); err == nil {
		t.Fatal("missing executable resolved")
	}
}

func codexVersionTestSpec(t *testing.T) *codexLaunchSpec {
	t.Helper()
	return &codexLaunchSpec{
		exe: filepath.Join(t.TempDir(), "codex"),
		env: []string{"PATH=/usr/bin:/bin", "HOME=/private/home"},
		cwd: t.TempDir(),
	}
}

func TestCheckCodexVersionDiscardsOutputAfterParsing(t *testing.T) {
	spec := codexVersionTestSpec(t)
	stdout := []byte("codex-cli 0.177.4\n")
	stderr := []byte("stderr-secret-should-be-discarded")
	run := func(_ context.Context, c tools.Cmd) (tools.CmdResult, error) {
		wantArgv := []string{spec.exe, "--version"}
		if !reflect.DeepEqual(c.Argv, wantArgv) {
			t.Fatalf("argv = %v, want %v", c.Argv, wantArgv)
		}
		if !reflect.DeepEqual(c.Env, spec.env) || c.Dir != spec.cwd || !c.ReapGroup || c.MaxOutput <= 0 {
			t.Fatalf("command does not use the exact isolated launch: %+v", c)
		}
		return tools.CmdResult{Stdout: stdout, Stderr: stderr}, nil
	}
	if err := checkCodexVersion(context.Background(), spec, run); err != nil {
		t.Fatalf("checkCodexVersion: %v", err)
	}
	for i, b := range stdout {
		if b != 0 {
			t.Fatalf("stdout byte %d was not discarded", i)
		}
	}
	for i, b := range stderr {
		if b != 0 {
			t.Fatalf("stderr byte %d was not discarded", i)
		}
	}
}

func TestCheckCodexVersionMalformedOutputIsGenericAndRedacted(t *testing.T) {
	secret := "version-stderr-secret-should-never-leak"
	for _, tc := range []struct {
		name string
		res  tools.CmdResult
	}{
		{"unreadable", tools.CmdResult{Stdout: []byte("not a version\n"), Stderr: []byte(secret)}},
		{"ambiguous", tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n"), Stderr: []byte("codex-cli 0.167.1\n" + secret)}},
		{"unbranded shim", tools.CmdResult{Stdout: []byte("mise 0.177.4\n"), Stderr: []byte(secret)}},
		{"nonzero", tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n"), Stderr: []byte(secret), ExitCode: 7}},
		{"incomplete", tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n"), Stderr: []byte(secret), OutputIncomplete: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(context.Context, tools.Cmd) (tools.CmdResult, error) { return tc.res, nil }
			err := checkCodexVersion(context.Background(), codexVersionTestSpec(t), run)
			want := "agent: Codex version isn't supported. Run fazai doctor to check the installation."
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want exactly %q", err, want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("stderr leaked in error %q", err.Error())
			}
		})
	}
}

func TestCheckCodexVersionPreservesContextAndGroupKillIdentity(t *testing.T) {
	killErr := &tools.GroupKillError{Err: errors.New("operation not permitted")}
	runnerSecret := errors.New("runner detail with version-secret-should-never-leak")
	run := func(context.Context, tools.Cmd) (tools.CmdResult, error) {
		return tools.CmdResult{Stderr: []byte("version-secret-should-never-leak")}, errors.Join(context.Canceled, killErr, runnerSecret)
	}
	err := checkCodexVersion(context.Background(), codexVersionTestSpec(t), run)
	if err == nil {
		t.Fatal("runner failure accepted")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error does not preserve context.Canceled: %v", err)
	}
	var gotKill *tools.GroupKillError
	if !errors.As(err, &gotKill) {
		t.Fatalf("error does not preserve GroupKillError identity: %v", err)
	}
	if gotKill != killErr {
		t.Fatalf("GroupKillError = %#v, want the original typed error", gotKill)
	}
	if !strings.Contains(err.Error(), "Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want fazai doctor hint", err.Error())
	}
	if strings.Contains(err.Error(), "version-secret") || strings.Contains(err.Error(), runnerSecret.Error()) {
		t.Fatalf("runner or stderr detail leaked in error %q", err.Error())
	}
}

func TestCheckCodexVersionRejectsLateSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	run := func(ctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
		<-ctx.Done()
		return tools.CmdResult{Stdout: []byte("codex-cli 0.177.4\n")}, nil
	}
	err := checkCodexVersion(ctx, codexVersionTestSpec(t), run)
	if err == nil {
		t.Fatal("success returned after the probe deadline was accepted")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline identity", err)
	}
	if !strings.Contains(err.Error(), "Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want fazai doctor hint", err.Error())
	}
}

func TestCheckCodexVersionContextDeadlineIsPreserved(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	run := func(ctx context.Context, _ tools.Cmd) (tools.CmdResult, error) {
		<-ctx.Done()
		return tools.CmdResult{}, ctx.Err()
	}
	started := time.Now()
	err := checkCodexVersion(ctx, codexVersionTestSpec(t), run)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline", err)
	}
	if !strings.Contains(err.Error(), "Run fazai doctor to check the installation.") {
		t.Fatalf("error = %q, want fazai doctor hint", err.Error())
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("version cancellation took %v", elapsed)
	}
}
