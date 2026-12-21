//go:build !windows

package browser

import (
	"os"
	"path/filepath"
	"testing"
)

// makePrivateSocketDir creates the directory of a testSocketPath path as ipc.Server.Listen
// would, for a test that binds a raw listener there instead.
func makePrivateSocketDir(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
}
