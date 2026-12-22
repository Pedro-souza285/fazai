package health

import "errors"

var errNoPrivateStorage = errors.New("health: macOS has no private storage for agent checks yet")

// defaultPrivateTree fails closed: the Codex and OpenCode checks run the real CLI against a
// private tree, and macOS has no memory filesystem to hold it. Nothing falls back to disk.
var defaultPrivateTree = noPrivateTree

func noPrivateTree([]string) (*privateTree, error) { return nil, errNoPrivateStorage }
