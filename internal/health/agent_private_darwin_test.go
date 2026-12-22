package health

import (
	"errors"
	"os"
	"testing"
)

// The shared Codex and OpenCode tests start stand-in functions, never a real CLI, and need some
// private tree to hand them: a folder in the temporary directory does.
func init() {
	defaultPrivateTree = func([]string) (*privateTree, error) { return injectedTree(os.MkdirTemp) }
}

func TestPrivateTreeFailsClosed(t *testing.T) {
	if tree, err := noPrivateTree(nil); tree != nil || !errors.Is(err, errNoPrivateStorage) {
		t.Fatalf("got %v, %v; want errNoPrivateStorage", tree, err)
	}
}
