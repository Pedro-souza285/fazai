//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The accessibility check's texts from internal/health on Linux and the exact lines doctor prints
// for them, title column included. The lines are spelled out so a changed title or layout fails.
const (
	a11ySkippedText = "Accessibility bus isn't checked in this build"
	a11yMissingText = "The accessibility bus isn't available"
	a11ySkippedLine = "  skip  Accessibility bus  Accessibility bus isn't checked in this build\n"
	a11yMissingLine = "  warn  Accessibility bus  The accessibility bus isn't available\n"
)

// posixOnly marks a test whose fixtures are POSIX: shell scripts posing as an agent CLI, /home
// paths, Linux desktop helpers (gtk-launch, xdg-open, wl-copy) or the AT-SPI backend.
func posixOnly(t *testing.T) { t.Helper() }

// writeSettingsFixture writes cfg/fazai/settings.json the way the settings store expects to
// find it on this platform (a 0700 directory and a 0600 file).
func writeSettingsFixture(t *testing.T, cfg string, data []byte) {
	t.Helper()
	dir := filepath.Join(cfg, "fazai")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}
