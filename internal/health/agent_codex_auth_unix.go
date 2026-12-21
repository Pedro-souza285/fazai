//go:build !windows

package health

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// linkCodexAuth links the user's existing regular auth.json (CODEX_HOME, else HOME/.codex) into
// codexHome. It never copies its contents, so there is nothing to hand back: finish is nil. A
// missing file is not a failure (hasFileAuth false): the status check reports it, including
// keyring-only logins.
func linkCodexAuth(base []string, codexHome string) (hasFileAuth bool, finish func() error, failed *Result) {
	const label = "Codex CLI"
	fail := func(summary, fix, detail string) (bool, func() error, *Result) {
		r := agentResult(label, Failed, summary, fix, detail)
		return false, nil, &r
	}
	sourceHome := envValue(base, "CODEX_HOME")
	if sourceHome == "" {
		sourceUserHome := envValue(base, "HOME")
		if sourceUserHome == "" {
			sourceUserHome, _ = os.UserHomeDir()
		}
		if sourceUserHome != "" {
			sourceHome = filepath.Join(sourceUserHome, ".codex")
		}
	}
	if sourceHome == "" {
		return false, nil, nil
	}
	sourceHome, err := filepath.Abs(sourceHome)
	if err != nil {
		return fail("Couldn't resolve the Codex login folder", "Set HOME or CODEX_HOME to an absolute path, then check again.", err.Error())
	}
	sourceAuth := filepath.Join(sourceHome, "auth.json")
	info, statErr := os.Stat(sourceAuth)
	switch {
	case statErr == nil:
		if !info.Mode().IsRegular() {
			return fail("Codex login file isn't a regular file",
				"Run codex login and sign in with ChatGPT.", "auth.json is not a regular file")
		}
		// Link the existing login file, never copy its contents. Runtime sessions consult the
		// same auth source without loading the user's Codex configuration.
		if err := os.Symlink(sourceAuth, filepath.Join(codexHome, "auth.json")); err != nil {
			return fail("Couldn't prepare a folder to check Codex CLI", "", err.Error())
		}
		return true, nil, nil
	case errors.Is(statErr, fs.ErrNotExist):
		return false, nil, nil
	default:
		return fail("Couldn't read Codex login state",
			"Check permissions on your Codex auth file, then run codex login status in a terminal.", statErr.Error())
	}
}
