package copybook

import (
	"strings"
	"testing"
)

func TestHistoryNotices(t *testing.T) {
	cases := []struct{ name, got, want string }{
		{"delete failed", HistoryDeleteFailed("Open the calendar", "fazai is working in this conversation; cancel it first"),
			"Couldn't delete “Open the calendar”. fazai is working in this conversation; cancel it first"},
		{"delete failed untitled", HistoryDeleteFailed("", "no such conversation"), "Couldn't delete this conversation. no such conversation"},
		{"delete failed no reason", HistoryDeleteFailed("Open the calendar", ""), "Couldn't delete “Open the calendar”"},
		{"restored", HistoryRestored("Open the calendar"), "“Open the calendar” couldn't be removed from disk and is back in your history"},
		{"restored untitled", HistoryRestored(""), "A conversation couldn't be removed from disk and is back in your history"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
		// Our own sentences have no colon; none of these inputs has one either.
		if strings.Contains(c.got, ":") {
			t.Errorf("%s uses a colon in prose: %q", c.name, c.got)
		}
	}
}

// Titles and diagnostics are the user's and the backend's words: punctuation passes through.
func TestHistoryNoticesKeepDataPunctuation(t *testing.T) {
	title, reason := "Fix: “the” 50% bug %s", "open /x: permission denied (100%)"
	if got, want := HistoryDeleteFailed(title, reason), "Couldn't delete “"+title+"”. "+reason; got != want {
		t.Errorf("delete failed = %q, want %q", got, want)
	}
	if got, want := HistoryRestored(title), "“"+title+"” couldn't be removed from disk and is back in your history"; got != want {
		t.Errorf("restored = %q, want %q", got, want)
	}
}
