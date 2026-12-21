//go:build !windows

package tools

import "testing"

// Absolute paths in the platform's own form, for tests that only check how a path is carried.
const (
	testWorkDir = "/work"
	testHome    = "/home/u"
)

// testMaxLine is the longest command line run_command accepts.
func testMaxLine(*testing.T) int { return maxCommandLen }

// wantShellArgv is the argv run_command must hand the runner for line.
func wantShellArgv(t *testing.T, line string) []string {
	t.Helper()
	return []string{"/bin/sh", "-c", line}
}
