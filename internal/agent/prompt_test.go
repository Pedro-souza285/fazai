package agent

import (
	"strings"
	"testing"
)

// Every build's prompt carries its platform constants in place and keeps the shared sections,
// browser suffix handling and approval rules the backends rely on.
func TestSystemPromptPlatformPartsInPlace(t *testing.T) {
	if platformDesktop == "" || a11yGapHint == "" {
		t.Fatal("platform desktop and accessibility hint must not be empty")
	}
	for _, want := range []string{
		"operates the user's " + platformDesktop + " on their behalf.",
		"use its pixels.\n- " + a11yGapHint + "\n\nOther tools",
		"run_command executes exactly the command string you give it." + runCommandShellHint + " The user must approve every run_command call unless yolo mode is on; yolo is the only bypass.",
	} {
		if !strings.Contains(systemPrompt, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if runCommandShellHint != "" && !strings.HasPrefix(runCommandShellHint, " ") {
		t.Error("the shell hint must start with a space to follow its sentence")
	}
	for _, section := range []string{"How to work", "Coordinates", "Accessibility elements", "Other tools", "Untrusted content", "Consequential actions", "Interruptions"} {
		if !strings.Contains(systemPrompt, "\n\n"+section+"\n- ") {
			t.Errorf("system prompt lacks section %q", section)
		}
	}
	for _, bad := range []string{"  ", "\n- \n", "..", " ."} {
		if strings.Contains(systemPrompt, bad) {
			t.Errorf("system prompt has a joining artifact %q", bad)
		}
	}
}

// Every platform's prompt carries the zoom hint exactly once, in the Coordinates section.
func TestSystemPromptZoomHint(t *testing.T) {
	const hint = "- For a closer look, call screenshot with x, y, width and height in pixels of that output's last screenshot. This returns the box at up to native resolution. Use pixels in the zoomed image for subsequent pointer actions. Do not guess at text you cannot read.\n"
	if n := strings.Count(systemPrompt, hint); n != 1 {
		t.Fatalf("system prompt has %d zoom hints, want 1", n)
	}
	coords := strings.Index(systemPrompt, "\n\nCoordinates\n")
	a11y := strings.Index(systemPrompt, "\n\nAccessibility elements\n")
	at := strings.Index(systemPrompt, hint)
	if coords < 0 || a11y < 0 || at < coords || at > a11y {
		t.Fatalf("zoom hint at %d is outside the Coordinates section (%d..%d)", at, coords, a11y)
	}
}

// The runtime suffix (browser guidance in phase 2) follows the shared prompt verbatim on every
// platform and is the only part that varies at runtime.
func TestSystemPromptWithBrowserSuffix(t *testing.T) {
	suffix := "Browser\n- The browser tools act on the user's browser tabs; tab pixels are not desktop coordinates. …"
	got := systemPromptWithSuffix(suffix)
	if got != systemPrompt+"\n\n"+suffix {
		t.Fatalf("prompt with suffix = %q", got)
	}
	if !strings.HasPrefix(got, systemPrompt) || strings.Count(got, suffix) != 1 {
		t.Fatal("suffix did not follow the shared prompt exactly once")
	}
	if systemPromptWithSuffix("") != systemPrompt {
		t.Fatal("empty suffix changed the shared prompt")
	}
}
