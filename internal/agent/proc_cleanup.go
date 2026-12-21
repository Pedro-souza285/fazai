package agent

import "errors"

// errCleanupRefused reports private files deliberately kept because processes that may still
// use them could not be shown to have ended.
var errCleanupRefused = errors.New("private files were kept: agent processes may still be using them")

// gatedCleanup runs cleanup only when the agent's processes were seen to have ended. Otherwise
// it refuses with errCleanupRefused and leaves the private tree (working directory, copied
// credentials) in place: deleting or rewriting files a live process may still use is worse than
// keeping them. Nothing removes such a tree automatically later except OpenCode's startup
// stale-session cleaner; a kept Claude or Codex tree stays until removed by hand.
func gatedCleanup(drained bool, cleanup func() error) error {
	if !drained {
		return errCleanupRefused
	}
	if cleanup == nil {
		return nil
	}
	return cleanup()
}
