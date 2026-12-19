package copybook

import "fmt"

// History page notices. Titles are the user's own words and reasons are the backend's own
// diagnostics: both are shown literally, whatever punctuation they hold. The surrounding sentences
// are ours, written without colons.
const (
	historyDeleteFailedTitled   = "Couldn't delete “%s”"
	historyDeleteFailedUntitled = "Couldn't delete this conversation"
	historyRestoredTitled       = "“%s” couldn't be removed from disk and is back in your history"
	historyRestoredUntitled     = "A conversation couldn't be removed from disk and is back in your history"
)

// HistoryDeleteFailed says a delete was refused. reason is the controller's error text, if any.
func HistoryDeleteFailed(title, reason string) string {
	s := historyDeleteFailedUntitled
	if title != "" {
		s = fmt.Sprintf(historyDeleteFailedTitled, title)
	}
	if reason == "" {
		return s
	}
	return s + ". " + reason
}

// HistoryRestored says a conversation reappeared because the store could not delete its file.
func HistoryRestored(title string) string {
	if title == "" {
		return historyRestoredUntitled
	}
	return fmt.Sprintf(historyRestoredTitled, title)
}
