//go:build windows

package agent

import (
	"strings"
	"testing"
)

func TestSystemPromptNamesWindows(t *testing.T) {
	for _, want := range []string{
		"operates the user's Windows desktop on their behalf",
		// Accessibility comes from UI Automation, whose gap is games and drawn surfaces.
		"The elements come from UI Automation.",
		"games, canvas-drawn and some custom-drawn windows",
		// run_command's shell is the system cmd.exe, one line, never sh.
		"run_command executes exactly the command string you give it. On Windows it runs as a single line through cmd.exe /d /s /c",
		"write cmd.exe syntax, not POSIX shell syntax",
		"powershell -NoProfile -Command",
		// The shell note sits before the approval rule and leaves it intact.
		"-Command invocation explicitly. The user must approve every run_command call unless yolo mode is on",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Errorf("the Windows prompt lacks %q", want)
		}
	}
	for _, bad := range []string{"Wayland", "Linux", "AT-SPI", "--force-renderer-accessibility", "/bin/sh"} {
		if strings.Contains(systemPrompt, bad) {
			t.Errorf("the Windows prompt still says %q", bad)
		}
	}
}
