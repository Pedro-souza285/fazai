//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Every fixture lives under t.TempDir.

func lstatMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode()
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %v", dir, entries)
	}
}

func TestTraceFileIsPrivate(t *testing.T) {
	dir := traceFixtureDir(t)
	f, err := createTrace(dir+"/", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if filepath.Dir(f.Name()) != dir {
		t.Errorf("trace at %s, want inside %s", f.Name(), dir)
	}
	if m := lstatMode(t, dir); !m.IsDir() || m.Perm()&0o077 != 0 {
		t.Errorf("trace folder mode %v, want a private directory", m)
	}
	if m := lstatMode(t, f.Name()); !m.IsRegular() || m.Perm() != 0o600 {
		t.Errorf("trace file mode %v, want 0600", m)
	}
}

func TestTraceRejectsSharedFolder(t *testing.T) {
	dir := traceFixtureDir(t)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if f, err := createTrace(dir, time.Now()); err == nil {
		f.Close()
		t.Fatal("created a trace in a folder others can read")
	}
	if m := lstatMode(t, dir); m.Perm() != 0o755 {
		t.Errorf("folder mode now %v: it must never be changed", m)
	}
	assertEmptyDir(t, dir)
}

func TestTraceRejectsSymlinkedFolder(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, err := createTrace(link, time.Now()); err == nil {
		f.Close()
		t.Fatal("followed a symlinked trace folder")
	}
	assertEmptyDir(t, target)
}

func TestTraceRejectsFileAsFolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if f, err := createTrace(path, time.Now()); err == nil {
		f.Close()
		t.Fatal("used a file as the trace folder")
	}
}

// A planted symlink with the trace's name is an existing name: the run moves to the next suffix
// and the link's target is never opened.
func TestTraceNeverFollowsPlantedFileLink(t *testing.T) {
	dir := traceFixtureDir(t)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 9, 8, 7, 0, time.Local)
	if err := os.Symlink(victim, filepath.Join(dir, "fazai-trace-20261221-090807.jsonl")); err != nil {
		t.Fatal(err)
	}
	f, err := createTrace(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("x\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(f.Name()) != "fazai-trace-20261221-090807-2.jsonl" {
		t.Errorf("trace at %s", f.Name())
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "keep" {
		t.Errorf("victim now %q (%v)", b, err)
	}
}
