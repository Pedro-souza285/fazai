//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A systemd --user service starts with PATH=/usr/local/bin:/usr/bin, so a CLI the user installed
// in ~/.local/bin (Claude Code's own installer) must still be found.
func TestLookPathFindsPerUserInstalls(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir()) // empty: nothing on PATH
	write := func(rel string, mode os.FileMode) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if _, err := LookPath("fazai-agent-x"); err == nil || !strings.Contains(err.Error(), "~/.local/bin") {
		t.Fatalf("missing everywhere: want an error naming the folders, got %v", err)
	}
	write(".opencode/bin/fazai-agent-x", 0o755)
	want := write(".local/bin/fazai-agent-x", 0o755)
	if got, err := LookPath("fazai-agent-x"); err != nil || got != want {
		t.Fatalf("got %q, %v; want %q (~/.local/bin comes first)", got, err, want)
	}

	// Not executable: skipped, not returned.
	write(".local/bin/fazai-agent-y", 0o644)
	if _, err := LookPath("fazai-agent-y"); err == nil {
		t.Fatal("a non-executable file must not be found")
	}

	// PATH still wins over the fallback.
	onPath := t.TempDir()
	p := filepath.Join(onPath, "fazai-agent-x")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", onPath)
	if got, err := LookPath("fazai-agent-x"); err != nil || got != p {
		t.Fatalf("got %q, %v; want the PATH copy %q", got, err, p)
	}

	// Names with a slash are never searched for.
	t.Setenv("PATH", t.TempDir())
	if _, err := LookPath("bin/fazai-agent-x"); err == nil {
		t.Fatal("a relative path must not fall back to the home folders")
	}
}

func TestResolveExecutableUsesPerUserInstalls(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	p := filepath.Join(home, ".local", "bin", "claude")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := resolveExecutable("", "claude"); err != nil || got != p {
		t.Fatalf("got %q, %v; want %q", got, err, p)
	}
}
