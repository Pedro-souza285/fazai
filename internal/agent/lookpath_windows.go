//go:build windows

package agent

import (
	"os/exec"
	"path/filepath"
)

// lookPath on Windows is exec.LookPath: agent CLIs there are found through the PATH in the
// session's environment (winsys.ResolveAgent), and installers add their folders to the user PATH.
func lookPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	return filepath.Abs(p)
}
