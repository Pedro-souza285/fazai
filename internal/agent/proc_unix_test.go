//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"testing"
)

// POSIX-only process and path tests. Their Windows counterparts are in proc_windows_test.go.

func TestResolveExecutable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "tool")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	got, err := resolveExecutable("tool", "")
	if err != nil || got != exe {
		t.Fatalf("by name = %q, %v", got, err)
	}
	got, err = resolveExecutable("", "tool")
	if err != nil || got != exe {
		t.Fatalf("fallback = %q, %v", got, err)
	}
	if got, err = resolveExecutable(exe, ""); err != nil || got != exe {
		t.Fatalf("absolute = %q, %v", got, err)
	}
	if _, err = resolveExecutable("missing-tool", ""); err == nil {
		t.Fatal("missing executable resolved")
	}
	if _, err = resolveExecutable("", ""); err == nil {
		t.Fatal("empty name resolved")
	}
}

func TestMakePrivateDir(t *testing.T) {
	run := t.TempDir()
	dir, err := makePrivateDir([]string{"XDG_RUNTIME_DIR=" + run})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) != run {
		t.Fatalf("dir %q not under runtime dir %q", dir, run)
	}
	st, err := os.Stat(dir)
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("stat = %v, %v", st, err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Fatalf("not empty: %v", ents)
	}
	// An unusable runtime dir falls back to the system temp dir.
	dir2, err := makePrivateDir([]string{"XDG_RUNTIME_DIR=/nonexistent-dir-for-test"})
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(dir2)
}

func TestMakePrivateDirIgnoresRelativeRuntimeDir(t *testing.T) {
	rel := t.TempDir()
	t.Chdir(filepath.Dir(rel))
	dir, err := makePrivateDir([]string{"XDG_RUNTIME_DIR=" + filepath.Base(rel)})
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) == rel || !filepath.IsAbs(dir) {
		t.Fatalf("relative runtime dir was used: %s", dir)
	}
}
