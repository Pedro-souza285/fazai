package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// codexSessionResolveError gives a session the same redacted answer Linux gives for a Codex
// executable that isn't there. Linux resolves a missing path and the version probe reports it;
// Windows resolution checks the file, so a missing program would otherwise surface the
// resolver's text instead of the doctor hint. Other resolution failures (an unsupported shim, a
// relative path) keep their own diagnostics. Health callers use ResolveCodexCommand directly
// and still see the wrapped resolver error.
func codexSessionResolveError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return codexVersionProbeFailure("did not complete", nil)
	}
	return err
}

// writeCodexConfigFile creates path exclusively inside its private directory with a DACL that
// grants only the current user from the moment it exists, writes content and verifies the file.
func writeCodexConfigFile(path, content string) error {
	f, err := winsys.CreatePrivateFile(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return fmt.Errorf("create Codex config: %w", err)
	}
	if _, err := io.WriteString(f, content); err != nil {
		return errors.Join(fmt.Errorf("write Codex config: %w", err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close Codex config: %w", err)
	}
	if err := winsys.VerifyPrivate(path); err != nil {
		return fmt.Errorf("verify Codex config: %w", err)
	}
	return nil
}
