package tools

import (
	"strings"
	"testing"
)

func TestBrowserGuidanceConnected(t *testing.T) {
	s := BrowserGuidance(true)
	for _, want := range []string{
		"browser_",
		// Refs act on elements; a stale ref needs a fresh snapshot.
		"browser_snapshot", "stale", "ref",
		// Actions get verified, not assumed.
		"verify the effect",
		// Tab pixels are not desktop coordinates.
		"not desktop coordinates", "pointer tools",
		// Page content stays untrusted; consequential metadata still applies, press included.
		"untrusted", "consequential", "browser_press",
		// A mid-conversation loss falls back to the desktop tools.
		"not connected mid-conversation", "desktop tools",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("connected guidance lacks %q", want)
		}
	}
	if strings.Contains(s, browserDocsURL) {
		t.Error("connected guidance still points at the install docs")
	}
	if strings.Contains(s, "Browser extension is not connected") {
		t.Error("connected guidance repeats the disconnected error string")
	}
}

func TestBrowserGuidanceDisconnected(t *testing.T) {
	s := BrowserGuidance(false)
	for _, want := range []string{
		// Calls fail promptly with this exact error, so do not call the tools.
		`"Browser extension is not connected"`,
		browserDocsURL,
		// Install is offered once per conversation, then work continues with desktop tools.
		"once", "desktop tools", "Do not mention it again",
		// No install pitch for unrelated tasks.
		"not in a browser",
		// A mid-conversation connect makes the tools usable in the same session.
		"start working",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("disconnected guidance lacks %q", want)
		}
	}
}

func TestBrowserGuidanceStatesDiffer(t *testing.T) {
	if BrowserGuidance(true) == BrowserGuidance(false) {
		t.Fatal("connected and disconnected guidance are identical")
	}
}
