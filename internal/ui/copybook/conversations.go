package copybook

import (
	"fmt"
	"time"
)

// Conversations page copy. Conversation titles, messages, step titles and error text are the
// user's or the backend's own words and are never looked up here; they are shown literally.
const (
	ConversationsTitle    Key = "Conversations"
	ConversationsNew      Key = "New conversation"
	ConversationsBack     Key = "Back"
	ConversationsUntitled Key = "Untitled conversation"

	ConversationsLoading     Key = "Loading conversations…"
	ConversationsEmpty       Key = "No conversations yet"
	ConversationsEmptyHint   Key = "Ask fazai something and the conversation shows up here."
	ConversationsListFailed  Key = "Couldn't read your conversations"
	ConversationsPartial     Key = "Some conversations couldn't be read"
	ConversationsRetry       Key = "Try again"
	ConversationsDismiss     Key = "Dismiss"
	ConversationsPick        Key = "Select a conversation to read it."
	ConversationsCurrent     Key = "Current conversation"
	ConversationsArchived    Key = "Archived"
	ConversationsOpening     Key = "Loading…"
	ConversationsOpenFailed  Key = "Couldn't open this conversation"
	ConversationsNothingSaid Key = "Nothing has been said in this conversation yet."

	ConversationsYou       Key = "You"
	ConversationsAssistant Key = "fazai"

	ConversationsDelete   Key = "Delete"
	ConversationsCancel   Key = "Cancel"
	ConversationsDeleting Key = "Deleting…"

	ConversationsStepDone       Key = "Done"
	ConversationsStepFailed     Key = "Failed"
	ConversationsStepDenied     Key = "Denied"
	ConversationsStepUnfinished Key = "Didn't finish"
	ConversationsShowMore       Key = "Show more"
	ConversationsShowLess       Key = "Show less"
)

// Formats private to this file; the functions below are the boundary a locale reimplements.
const (
	conversationsSep             = " · "
	conversationsTurnOne         = "%d turn"
	conversationsTurnOther       = "%d turns"
	conversationsConfirmTitled   = "Delete “%s”? This can't be undone."
	conversationsConfirmUntitled = "Delete this conversation? This can't be undone."
	conversationsStarted         = "Started %s"
	conversationsYesterday       = "Yesterday %s"
	conversationsClock           = "15:04"
	conversationsDay             = "Jan 2"
	conversationsDayYear         = "Jan 2, 2006"
)

// ConversationsJoin joins the non-empty parts of a meta line with a middle dot.
func ConversationsJoin(parts ...string) string {
	out := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if out != "" {
			out += conversationsSep
		}
		out += p
	}
	return out
}

// ConversationsTurns counts turns with a singular form for one; zero says nothing.
func ConversationsTurns(n int) string {
	switch {
	case n <= 0:
		return ""
	case n == 1:
		return fmt.Sprintf(conversationsTurnOne, n)
	default:
		return fmt.Sprintf(conversationsTurnOther, n)
	}
}

// ConversationsConfirmDelete is the inline delete question. title is the user's own words.
func ConversationsConfirmDelete(title string) string {
	if title == "" {
		return conversationsConfirmUntitled
	}
	return fmt.Sprintf(conversationsConfirmTitled, title)
}

// ConversationsStarted says when a conversation began, e.g. "Started Dec 17, 09:30".
func ConversationsStarted(t, now time.Time) string {
	w := ConversationsWhen(t, now)
	if w == "" {
		return ""
	}
	return fmt.Sprintf(conversationsStarted, w)
}

// ConversationsWhen is a short timestamp relative to now in now's location: the time today,
// "Yesterday 09:30", the day this year, or the day and year. The zero time says nothing.
func ConversationsWhen(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.In(now.Location())
	y, m, d := now.Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	switch {
	case !t.Before(today) && t.Before(today.AddDate(0, 0, 1)):
		return t.Format(conversationsClock)
	case !t.Before(today.AddDate(0, 0, -1)) && t.Before(today):
		return fmt.Sprintf(conversationsYesterday, t.Format(conversationsClock))
	case t.Year() == y:
		return t.Format(conversationsDay)
	default:
		return t.Format(conversationsDayYear)
	}
}
