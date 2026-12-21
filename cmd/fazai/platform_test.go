package main

import (
	"os"
	"path/filepath"
	"testing"
)

// testSocket returns root/run/s.sock under a fresh, exclusively created short temp root, removed
// after the test. t.TempDir carries the test name and can pass the sun_path limit. run is left
// for ipc.Server.Listen to create: on Linux a 0700 directory, on Windows a protected private one
// below a trusted root, which is how ipc treats a FAZAI_SOCKET override even when the temp folder
// grants other accounts access. Only the root this call created is ever removed.
func testSocket(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "fz")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove test socket root %s: %v", root, err)
		}
	})
	return filepath.Join(root, "run", "s.sock")
}
