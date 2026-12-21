package browser

import (
	"path/filepath"
	"testing"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// makePrivateSocketDir creates the directory of a testSocketPath path as ipc.Server.Listen
// would (a protected DACL for the user), so ipc.Dial accepts a raw listener bound there.
func makePrivateSocketDir(t *testing.T, path string) {
	t.Helper()
	dir := filepath.Dir(path)
	if _, err := winsys.MkdirPrivate(filepath.Dir(dir), filepath.Base(dir)); err != nil {
		t.Fatal(err)
	}
}
