package hexapi

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nathabonfim59/fazai/internal/winsys"
)

// DefaultDiscoveryPath returns where Hex for Windows writes its discovery file: its support
// folder, HEX_APPLICATION_SUPPORT_DIR when set to an absolute path, else %APPDATA%\hex.
// Relative or unset values are ignored, as XDG_DATA_HOME is on Linux.
func DefaultDiscoveryPath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("HEX_APPLICATION_SUPPORT_DIR")); dir != "" && filepath.IsAbs(dir) {
		return filepath.Join(dir, "local-api.json"), nil
	}
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" || !filepath.IsAbs(appData) {
		return "", errors.New("resolve the profile folder for Hex discovery: %APPDATA% is unset or not an absolute path")
	}
	return filepath.Join(appData, "hex", "local-api.json"), nil
}

// readDiscoveryFile reads at most maxDiscoveryBytes of the discovery file without following a
// reparse point at path: a symlink or junction there could point fazai at a file another
// account controls, so it is invalid discovery rather than followed. Windows has no FIFOs in
// the file system; a directory, device or non-local path is invalid too. Errors carry the
// path only, never file bytes (the file holds the bearer token).
func readDiscoveryFile(path string) ([]byte, error) {
	data, err := winsys.ReadFileNoFollow(path, maxDiscoveryBytes)
	if err == nil {
		return data, nil
	}
	var pathErr *os.PathError
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("Hex discovery file not found: %w", ErrNotRunning)
	case errors.Is(err, winsys.ErrReparse):
		return nil, fmt.Errorf("Hex discovery path is a symlink or junction: %w", ErrInvalidDiscovery)
	case errors.As(err, &pathErr):
		// Open, stat and read failures (access denied, sharing violation) stay plain errors,
		// as on Linux: the file may be fine and the user's access is what needs fixing.
		return nil, fmt.Errorf("read Hex discovery file: %w", err)
	default:
		// winsys reports wrong kinds (directory, device), non-local paths and the size limit
		// as plain errors; all of them mean the discovery path is not a usable file.
		return nil, fmt.Errorf("Hex discovery path is not a regular file within %d bytes (%v): %w", maxDiscoveryBytes, err, ErrInvalidDiscovery)
	}
}
