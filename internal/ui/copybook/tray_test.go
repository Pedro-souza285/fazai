package copybook_test

import (
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// englishTray pins each tray key to its exact English copy.
var englishTray = map[copybook.Key]string{
	copybook.TrayTitle:           "fazai",
	copybook.TrayTalk:            "Talk",
	copybook.TrayStopListening:   "Stop listening",
	copybook.TrayTypeRequest:     "Type a request",
	copybook.TrayNewConversation: "New conversation",
	copybook.TrayOpen:            "Open fazai",
	copybook.TrayYoloMode:        "Yolo mode",
	copybook.TrayPause:           "Pause",
	copybook.TrayResume:          "Resume",
	copybook.TrayQuit:            "Quit",
}

func TestEnglishTrayStrings(t *testing.T) {
	for k, want := range englishTray {
		if got := copybook.Text(k); got != want {
			t.Errorf("Text(%q) = %q, want %q", k, got, want)
		}
	}
}

// TestTrayCopyStyle enforces docs/design.md over the resolved tray strings: nonempty, no
// exclamation marks, no ASCII ellipsis, no newlines or stray whitespace.
func TestTrayCopyStyle(t *testing.T) {
	for k := range englishTray {
		s := copybook.Text(k)
		if s == "" {
			t.Errorf("Text(%q) is empty", k)
			continue
		}
		if strings.Contains(s, "!") {
			t.Errorf("%q = %q contains an exclamation mark", k, s)
		}
		if strings.Contains(s, "..") {
			t.Errorf("%q = %q uses ASCII dots instead of “…”", k, s)
		}
		if strings.ContainsAny(s, "\n\t") {
			t.Errorf("%q = %q is not a single line", k, s)
		}
		if s != strings.TrimSpace(s) {
			t.Errorf("%q = %q has stray whitespace", k, s)
		}
	}
}
