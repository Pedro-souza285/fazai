//go:build !windows

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// platformEnvAllow adds nothing on POSIX: envAllow already names what the CLIs need.
var platformEnvAllow []string

// envFold is the identity on POSIX, where variable names are case-sensitive.
func envFold(k string) string { return k }

// newWorkDir creates Claude's empty private working directory and returns how to remove it.
func newWorkDir(env []string) (string, func() error, error) {
	dir, err := makePrivateDir(env)
	if err != nil {
		return "", nil, err
	}
	return dir, func() error { return os.RemoveAll(dir) }, nil
}

// makePrivateDir creates an empty 0700 working directory, preferring the tmpfs runtime dir (when
// it is an absolute path to an existing directory) so nothing Claude Code might write there
// reaches disk.
func makePrivateDir(env []string) (string, error) {
	base := ""
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "XDG_RUNTIME_DIR="); ok && filepath.IsAbs(v) {
			if st, err := os.Stat(v); err == nil && st.IsDir() {
				base = v
			}
		}
	}
	dir, err := os.MkdirTemp(base, "fazai-claude-")
	if err != nil {
		return "", fmt.Errorf("create private working directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("secure private working directory: %w", err)
	}
	return dir, nil
}
