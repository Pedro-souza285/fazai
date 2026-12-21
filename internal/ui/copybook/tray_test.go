package copybook_test

import (
	"errors"
	"fmt"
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
	copybook.YoloRequiresIdle:    "Yolo mode can be turned on when fazai is idle.",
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

// yoloRefusal has the method the backend marks its Yolo refusal with.
type yoloRefusal struct{ requiresIdle bool }

func (e yoloRefusal) Error() string          { return "orchestrator: turn is running" }
func (e yoloRefusal) YoloRequiresIdle() bool { return e.requiresIdle }

func TestYoloRefusal(t *testing.T) {
	copied := copybook.Text(copybook.YoloRequiresIdle)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"unrelated", errors.New("settings are locked"), ""},
		{"refusal", yoloRefusal{true}, copied},
		{"wrapped", fmt.Errorf("ctl: %w", fmt.Errorf("update settings: %w", yoloRefusal{true})), copied},
		{"joined", errors.Join(errors.New("other"), yoloRefusal{true}), copied},
		{"false", yoloRefusal{false}, ""},
		{"wrapped false", fmt.Errorf("ctl: %w", yoloRefusal{false}), ""},
		{"same words without the method", errors.New(yoloRefusal{true}.Error()), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := copybook.YoloRefusal(tc.err); got != tc.want {
				t.Errorf("YoloRefusal(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}
