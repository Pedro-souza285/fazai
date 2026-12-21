package browser

import (
	"os"
	"path/filepath"
	"testing"
)

// testSocketPath returns root/run/f.sock under a fresh, short temp root. ipc.Server.Listen makes
// run private itself (0700 on Linux, a protected DACL on Windows) and trusts root as the caller's
// choice, so root may carry the temp dir's broader permissions. The root is short because
// Windows AF_UNIX paths must fit sun_path, which t.TempDir's per-test names can overrun. The run
// directory does not exist until Listen, so a client dialing first sees a daemon that is not
// running, not a refused directory.
func testSocketPath(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "fz")
	if err != nil {
		t.Fatal(err)
	}
	// Registered before any listener's cleanup, so it runs after the listener has closed.
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Errorf("remove socket root: %v", err)
		}
	})
	return filepath.Join(root, "run", "f.sock")
}
