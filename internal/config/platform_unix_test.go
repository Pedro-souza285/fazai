//go:build !windows

package config

import (
	"os"
	"syscall"
	"testing"
)

// tooLargeText is the phrase an oversized file's load error carries on this platform.
const tooLargeText = "too large"

// mkfifo creates a named pipe at path for the non-regular-file tests.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
}

// symlink creates a symlink; every Unix test account may.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// posixOnly marks a test whose expectations are POSIX paths, modes or environment.
func posixOnly(t *testing.T) { t.Helper() }

// assertPrivate checks the modes fazai gives what it writes: 0600 files, 0700 dirs.
func assertPrivate(t *testing.T, file string, dirs ...string) {
	t.Helper()
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("%s mode %v, want 0600", file, info.Mode().Perm())
	}
	for _, dir := range dirs {
		d, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if d.Mode().Perm() != 0o700 {
			t.Fatalf("%s mode %v, want 0700", dir, d.Mode().Perm())
		}
	}
}
