package copybook_test

import (
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// englishHUD pins each HUD key to its exact English copy.
var englishHUD = map[copybook.Key]string{
	copybook.HUDListening:    "Listening…",
	copybook.HUDTranscribing: "Transcribing…",
	copybook.HUDThinking:     "Thinking…",
	copybook.HUDActing:       "Working…",
	copybook.HUDWaiting:      "Approval needed",
	copybook.HUDPaused:       "Paused",
	copybook.HUDDone:         "Done",
	copybook.HUDError:        "Something went wrong",

	copybook.HUDPauseFallback: "You took over the mouse or keyboard",
	copybook.HUDTakeoverOff:   "Takeover detection is off",
	copybook.HUDEntryPrompt:   "Type a request…",
	copybook.HUDYolo:          "Yolo mode",

	copybook.HUDAllow:    "Allow",
	copybook.HUDDeny:     "Deny",
	copybook.HUDResume:   "Resume",
	copybook.HUDStop:     "Stop",
	copybook.HUDClose:    "Close",
	copybook.HUDExpand:   "Expand",
	copybook.HUDCollapse: "Collapse",
	copybook.HUDPrevious: "Previous",
	copybook.HUDNext:     "Next",

	copybook.HUDA11yCapsule:       "fazai status",
	copybook.HUDA11yEntry:         "Type a request",
	copybook.HUDA11yExpandReply:   "Expand reply",
	copybook.HUDA11yCollapseReply: "Collapse reply",
}

func TestEnglishStrings(t *testing.T) {
	for k, want := range englishHUD {
		if got := copybook.Text(k); got != want {
			t.Errorf("Text(%q) = %q, want %q", k, got, want)
		}
	}
}

func TestPageN(t *testing.T) {
	for n, want := range map[int]string{1: "Page 1", 12: "Page 12"} {
		if got := copybook.PageN(n); got != want {
			t.Errorf("PageN(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestCopyStyle enforces docs/design.md over the resolved HUD strings: nonempty, no
// exclamation marks, "…" only as the single character, no newlines or stray whitespace.
func TestCopyStyle(t *testing.T) {
	for k := range englishHUD {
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
