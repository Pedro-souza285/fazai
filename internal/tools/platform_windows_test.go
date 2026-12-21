package tools

import (
	"testing"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// Absolute paths in the platform's own form, for tests that only check how a path is carried.
const (
	testWorkDir = `C:\work`
	testHome    = `C:\Users\u`
)

// testMaxLine is the longest command line run_command accepts: cmd.exe's limit, less the
// executable, switches and quotes that share it, is lower than maxCommandLen.
func testMaxLine(t *testing.T) int {
	t.Helper()
	exe, err := trustedCmdExe()
	if err != nil {
		t.Fatal(err)
	}
	return maxCmdExeLine - len(utf16.Encode([]rune(windows.EscapeArg(exe)+` /d /s /c ""`)))
}

// wantShellArgv is the argv run_command must hand the runner for line: the system's cmd.exe.
func wantShellArgv(t *testing.T, line string) []string {
	t.Helper()
	exe, err := trustedCmdExe()
	if err != nil {
		t.Fatal(err)
	}
	return []string{exe, "/d", "/s", "/c", line}
}
