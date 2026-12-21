package hexapi

import "testing"

// mkfifo skips: Windows has no FIFOs in the file system, so the case cannot arise there.
func mkfifo(t *testing.T, _ string) {
	t.Helper()
	t.Skip("Windows has no FIFOs in the file system")
}

// posixOnly skips a test whose expectations are POSIX paths, environment or link handling;
// the Windows behavior has tests of its own in discovery_windows_test.go.
func posixOnly(t *testing.T) {
	t.Helper()
	t.Skip("POSIX-specific expectations")
}
