package agent

import (
	"errors"
	"testing"
)

// testMemoryRoot skips the shared tests of private trees: macOS has none yet.
func testMemoryRoot(t *testing.T) string {
	t.Helper()
	t.Skip("macOS has no private storage for agent state yet")
	return ""
}

// verifyMemoryDir lets the shared fixtures compile; testMemoryRoot skips them before they ask.
func verifyMemoryDir(string) error { return errNoPrivateStorage }

// Without a checked place to put them, no login and no session state may be written.
func TestPrivateStorageFailsClosed(t *testing.T) {
	for name, make := range map[string]func([]string) (*privateDir, error){
		"private directory": func(env []string) (*privateDir, error) { return newPrivateDir(env, codexMemoryPrefix) },
		"OpenCode session":  openCodeSessionPrivateDir,
	} {
		dir, err := make([]string{"XDG_RUNTIME_DIR=" + t.TempDir()})
		if dir != nil || !errors.Is(err, errNoPrivateStorage) {
			t.Errorf("%s = %v, %v; want errNoPrivateStorage", name, dir, err)
		}
	}
}
