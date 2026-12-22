package hexapi

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// hideStartWindow keeps Windows from opening a console window for hex: the daemon has no console
// to share when it was started from the desktop.
func hideStartWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}
