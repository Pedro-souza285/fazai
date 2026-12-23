package layout_test

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
)

func TestVisibleCommandShowsHiddenCharacters(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"plain", "ls -la ~/Área\n\tcat 'ação' 日本 👍", "ls -la ~/Área\n\tcat 'ação' 日本 👍"},
		{"right-to-left override", "rm \u202egpj.exe", "rm \ufffdgpj.exe"},
		{"isolate", "a\u2066b\u2069c", "a\ufffdb\ufffdc"},
		{"zero-width space", "cu\u200brl", "cu\ufffdrl"},
		{"joiner", "cu\u200drl", "cu\ufffdrl"},
		{"soft hyphen", "cu\u00adrl", "cu\ufffdrl"},
		{"tag characters", "ls\U000e0072\U000e006d", "ls\ufffd\ufffd"},
		{"variation selector", "ls\ufe0f", "ls\ufffd"},
		{"Hangul filler", "ls \u3164", "ls \ufffd"},
		{"line separator", "ls\u2028rm", "ls\ufffdrm"},
		{"carriage return and escape", "rm x\rls\x1b[0m", "rm x\ufffdls\ufffd[0m"},
		{"invalid UTF-8", "ls \xff", "ls \ufffd"},
	} {
		if got := layout.VisibleCommand(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestVisibleProseKeepsEmoji(t *testing.T) {
	const emoji = "Send ❤️ to 👩‍💻"
	if got := layout.VisibleProse(emoji); got != emoji {
		t.Errorf("%q, want it unchanged", got)
	}
	if got, want := layout.VisibleProse("Delete \u202etxt.a"), "Delete \ufffdtxt.a"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
