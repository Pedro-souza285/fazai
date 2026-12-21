//go:build !windows

package agent

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

// codexSessionResolveError keeps the Linux resolution error as it always was: a missing
// explicit path resolves and is then reported by the version probe.
func codexSessionResolveError(err error) error { return err }

// writeCodexConfigFile creates path exclusively with mode 0600, writes content and verifies a
// regular 0600 file owned by this process.
func writeCodexConfigFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create Codex config: %w", err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("secure Codex config: %w", err)
	}
	if _, err := io.WriteString(f, content); err != nil {
		_ = f.Close()
		return fmt.Errorf("write Codex config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close Codex config: %w", err)
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("verify Codex config: %w", err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		return fmt.Errorf("Codex config has mode %v, want regular 0600", st.Mode())
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("Codex config owner information unavailable")
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("Codex config is owned by uid %d, want %d", sys.Uid, os.Geteuid())
	}
	return nil
}
