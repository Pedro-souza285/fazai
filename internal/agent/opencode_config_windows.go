package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// openCodeSessionPrivateDir creates the session root as a fresh private tree under
// LOCALAPPDATA\fazai\private: a protected DACL granting only the current user, inherited by
// everything OpenCode writes inside, including the copied login database.
func openCodeSessionPrivateDir(baseEnv []string) (*privateDir, error) {
	return newPrivateDir(baseEnv, openCodeSessionMemoryPrefix)
}

// openCodeSessionCleanup releases the session's marker handle (it denies delete sharing), then
// removes the tree the way the stale cleaner does: the marker is reopened exclusively, the
// contents go first and the marker and root last, each through a handle to the object checked.
// If any content cannot be removed the marker stays, so the root remains recognizable and a later
// stale pass retries it; the tree is never handed to a recursive removal that could delete the
// marker first. Cleanup runs only after the child has exited. A stale cleaner that takes the
// released marker first removes this same verified tree, which counts as done.
func openCodeSessionCleanup(priv *privateDir, releaseLock func() error) func() error {
	var mu sync.Mutex
	done := false
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return nil
		}
		if err := releaseLock(); err != nil {
			return err
		}
		if err := priv.verifyRoot(); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				done = true
				return nil
			}
			return fmt.Errorf("clean up OpenCode private session: %w", err)
		}
		budget := openCodeStaleMaxPassEntries
		handled, err := removeOpenCodeMarkedRoot(priv.root, &budget, nil)
		if err != nil {
			return fmt.Errorf("clean up OpenCode private session: %w", err)
		}
		if !handled {
			if _, statErr := os.Lstat(priv.root); errors.Is(statErr, os.ErrNotExist) {
				done = true
				return nil // a stale cleaner removed it after the release
			}
			return fmt.Errorf("clean up OpenCode private session: the session folder could not be verified for removal")
		}
		// The tree was deleted through the verified handles. priv.remove is deliberately not
		// called: a folder recreated under the same name since is not this session's.
		done = true
		return nil
	}
}

// openCodeResolveError gives a missing or unusable OpenCode executable the catalog's prefix, as
// before Windows resolution moved ahead of the catalog: callers match "opencode model catalog:"
// and errors.Is(err, os.ErrNotExist).
func openCodeResolveError(err error) error {
	return fmt.Errorf("opencode model catalog: %w", err)
}

// openCodeCatalogExecutable is the name the launch catalog resolves. A native .exe is passed as
// its absolute path. For an npm shim the prefix is node.exe plus a script, which the catalog's
// own resolution cannot take back, so it gets the configured name instead: resolved again with
// the same base environment it names the same shim.
func openCodeCatalogExecutable(name string, cmd []string) string {
	if len(cmd) == 1 {
		return cmd[0]
	}
	if name == "" {
		return "opencode"
	}
	return name
}

// writeOpenCodeConfig creates a config exclusively, private to the user from the moment it
// exists, and verifies it before returning. The caller's private tree cleanup removes it on error.
func writeOpenCodeConfig(path string, content []byte) error {
	f, err := winsys.CreatePrivateFile(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return fmt.Errorf("create OpenCode config: %w", err)
	}
	if _, err := f.Write(content); err != nil {
		writeErr := fmt.Errorf("write OpenCode config: %w", err)
		if closeErr := f.Close(); closeErr != nil {
			return errors.Join(writeErr, fmt.Errorf("close OpenCode config: %w", closeErr))
		}
		return writeErr
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close OpenCode config: %w", err)
	}
	if err := verifyOpenCodePrivateFile(path); err != nil {
		return fmt.Errorf("verify OpenCode config: %w", err)
	}
	return nil
}

// prepareOpenCodePrivateDB creates the database folder and an empty database before any CLI
// process runs, so SQLite opens a file that is already private instead of creating one with the
// folder's default security.
func prepareOpenCodePrivateDB(path string) error {
	parent := filepath.Dir(path)
	if err := os.Mkdir(parent, 0o700); err != nil {
		return fmt.Errorf("create OpenCode private database directory: %w", err)
	}
	// The data-home folder was verified when the tree was made; the new folder below it must
	// itself be a plain private directory, not a reparse point.
	if _, err := winsys.VerifyPrivateDir(filepath.Dir(parent), filepath.Base(parent)); err != nil {
		return fmt.Errorf("verify OpenCode private database directory: %w", err)
	}
	f, err := winsys.CreatePrivateFile(parent, filepath.Base(path))
	if err != nil {
		return fmt.Errorf("create OpenCode private login database: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close OpenCode private login database: %w", err)
	}
	return verifyOpenCodePrivateDB(path)
}

func verifyOpenCodePrivateDB(path string) error {
	if err := verifyOpenCodePrivateFile(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("agent: OpenCode private login database was not created")
		}
		return fmt.Errorf("agent: OpenCode private login database: %w", err)
	}
	return nil
}

// verifyOpenCodePrivateFile requires a regular file (not a link or other reparse point) that
// only the current user can reach.
func verifyOpenCodePrivateFile(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("is %v, want a regular file", st.Mode().Type())
	}
	return winsys.VerifyPrivate(path)
}
