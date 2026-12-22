package agent

import "errors"

// errNoPrivateStorage ends every launch that needs a private tree. Codex and OpenCode keep logins
// and session state there; Linux holds it in a memory filesystem, and macOS has none that a normal
// user can mount. Until fazai has a checked place for it on macOS, nothing is written at all.
var errNoPrivateStorage = errors.New("agent: Codex and OpenCode aren't supported on macOS yet: fazai has no private storage for their logins there")

type privateBase struct{}

func newPrivateDir([]string, string) (*privateDir, error)     { return nil, errNoPrivateStorage }
func openCodeSessionPrivateDir([]string) (*privateDir, error) { return nil, errNoPrivateStorage }
func lockOpenCodeSession(*privateDir) (func() error, error)   { return nil, errNoPrivateStorage }
func verifyPrivateRoot(string) error                          { return errNoPrivateStorage }
func (d *privateDir) mkdirPlatform(string) (string, error)    { return "", errNoPrivateStorage }
func (d *privateDir) verifyBeforeRemove() error               { return errNoPrivateStorage }
func (d *privateDir) rootHeld(error) bool                     { return false }

// cleanStaleOpenCodeDirs has nothing to clean: no session directory can have been created.
func cleanStaleOpenCodeDirs([]string) error { return nil }
