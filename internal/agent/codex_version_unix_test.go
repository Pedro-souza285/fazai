//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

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
