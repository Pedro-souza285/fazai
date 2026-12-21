//go:build !windows

package hexapi

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// DefaultDiscoveryPath returns $XDG_DATA_HOME/hex/local-api.json when XDG_DATA_HOME is
// set to an absolute path, falling back to ~/.local/share/hex/local-api.json otherwise.
func DefaultDiscoveryPath() (string, error) {
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(xdg, "hex", "local-api.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for Hex discovery: %w", err)
	}
	return filepath.Join(home, ".local", "share", "hex", "local-api.json"), nil
}

// readDiscoveryFile reads at most maxDiscoveryBytes of a regular discovery file. A missing
// file means Hex isn't running; a FIFO, directory or oversized file is invalid discovery.
func readDiscoveryFile(path string) ([]byte, error) {
	// Open with O_NONBLOCK so a FIFO (named pipe) at the discovery path never blocks open;
	// regular files and symlinks to regular files open normally and pass the IsRegular check.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("Hex discovery file not found: %w", ErrNotRunning)
		}
		if errors.Is(err, syscall.ENXIO) {
			return nil, fmt.Errorf("Hex discovery path is not a regular file: %w", ErrInvalidDiscovery)
		}
		return nil, fmt.Errorf("open Hex discovery file: %w", err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat Hex discovery file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("Hex discovery path is not a regular file: %w", ErrInvalidDiscovery)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxDiscoveryBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read Hex discovery file: %w", err)
	}
	if len(data) > maxDiscoveryBytes {
		return nil, fmt.Errorf("Hex discovery file exceeds size limit: %w", ErrInvalidDiscovery)
	}
	return data, nil
}
