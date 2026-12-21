//go:build !windows

package agent

import (
	"fmt"
	"os"
)

// userHomeVar names the variable agent CLIs derive the user's home from.
const userHomeVar = "HOME"

// checkCodexHomeValue accepts any value on Linux, which has always resolved a relative
// CODEX_HOME or HOME against the current directory.
func checkCodexHomeValue(name, value string) error { return nil }

// statCodexAuth follows a symlinked auth.json on Linux: the private home links to the user's
// file by path, so a link the user keeps there is theirs to choose.
func statCodexAuth(home, auth string) (os.FileInfo, error) { return os.Stat(auth) }

// codexLoginPlatform needs no state on Linux: the private auth.json is a symlink, so Codex
// refreshes the user's own file in place and there is nothing to write back.
type codexLoginPlatform struct{}

// linkCodexLoginPlatform symlinks the user's auth.json into the private home. The file is never
// opened or copied, so no credentials leave the user's CODEX_HOME.
func linkCodexLoginPlatform(src, dst string) (codexLoginPlatform, error) {
	if err := os.Symlink(src, dst); err != nil {
		return codexLoginPlatform{}, fmt.Errorf("link Codex login into private home: %w", err)
	}
	if got, err := os.Readlink(dst); err != nil {
		return codexLoginPlatform{}, fmt.Errorf("verify Codex login link: %w", err)
	} else if got != src {
		return codexLoginPlatform{}, fmt.Errorf("agent: Codex login link points to %q, want %q", got, src)
	}
	return codexLoginPlatform{}, nil
}

func (codexLoginPlatform) finish() error { return nil }
