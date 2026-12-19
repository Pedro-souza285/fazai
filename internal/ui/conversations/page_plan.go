package conversations

import (
	"time"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// The page's GTK-free decisions: which layout a width gets, what each row, message and step
// says, and how little of the tree a new view has to touch. page*.go only applies them.

// layout is how the list and the transcript share the page.
type layout uint8

const (
	layoutCompact layout = iota // one pane at a time; the transcript has a way back
	layoutSplit                 // the list beside the transcript
)

// Pane widths, from the tokens. The list is a sidebar plus a section gap wide, so titles keep
// roughly 30 characters; the transcript needs its gutters plus 22 body ems, about 44
// characters a line, before it is worth showing beside the list.
// The type scale is a var in style, so these are too; nothing writes them.
var (
	listPaneW   = style.SidebarW + style.SectionGap
	readingMinW = 2*style.Gutter + 22*style.TypeBody.Size
	splitMinW   = listPaneW + 1 + readingMinW // the 1 is the hairline between the panes
)

// layoutFor picks the layout for the page's allocated width. An unallocated page (width 0)
// keeps what it has, so a hidden page never flips.
func layoutFor(width int, cur layout) layout {
	switch {
	case width <= 0:
		return cur
	case width >= splitMinW:
		return layoutSplit
	default:
		return layoutCompact
	}
}

// rowText is what one list row says.
type rowText struct {
	title, meta string
	busy        bool // a delete is waiting; the row doesn't take presses
}

func rowLabels(r Row, now time.Time) rowText {
	t := rowText{title: titleOr(r.Title)}
	switch {
	case r.Deleting:
		t.meta, t.busy = copybook.Text(copybook.ConversationsDeleting), true
	case r.Current:
		t.meta = copybook.ConversationsJoin(copybook.Text(copybook.ConversationsCurrent), copybook.ConversationsTurns(r.Turns))
	default:
		t.meta = copybook.ConversationsJoin(copybook.ConversationsWhen(r.Updated, now), copybook.ConversationsTurns(r.Turns))
	}
	return t
}

func titleOr(s string) string {
	if s == "" {
		return copybook.Text(copybook.ConversationsUntitled)
	}
	return s
}

// detailMeta is the line under the transcript title: current or archived, and when it began.
func detailMeta(d Detail, now time.Time) string {
	k := copybook.ConversationsCurrent
	if d.Archived {
		k = copybook.ConversationsArchived
	}
	return copybook.ConversationsJoin(copybook.Text(k), copybook.ConversationsStarted(d.Started, now))
}

// stepText is one step of a transcript: what it did, how it ended and, when there is one, the
// error of a failed step or else its detail (the command, the typed text).
type stepText struct {
	title, outcome, note string
	failed               bool // note is an error, not a detail
	long                 bool // note may not fit noteLines: offer to show it all
}

// noteLines bounds a step's note until the user asks for all of it.
const noteLines = 2

// noteLongRunes is where a note may spill past noteLines at the narrowest transcript: two
// lines of mono at readingMinW hold about this many characters (a mono glyph is about two
// thirds of its size wide).
var noteLongRunes = noteLines * (readingMinW - 2*style.Gutter) * 3 / (2 * style.TypeMono.Size)

func stepLabels(s *core.Step) stepText {
	if s == nil {
		return stepText{title: copybook.Text(copybook.ConversationsStepUnfinished)}
	}
	t := stepText{title: s.Title, note: s.Detail}
	if t.title == "" {
		t.title = s.Tool
	}
	switch s.Status {
	case core.StepOK:
		t.outcome = copybook.Text(copybook.ConversationsStepDone)
	case core.StepFailed:
		t.outcome = copybook.Text(copybook.ConversationsStepFailed)
		if s.Error != "" {
			t.note, t.failed = s.Error, true
		}
	case core.StepDenied:
		t.outcome = copybook.Text(copybook.ConversationsStepDenied)
	default: // a saved step still running was cut short
		t.outcome = copybook.Text(copybook.ConversationsStepUnfinished)
	}
	t.long = isLong(t.note)
	return t
}

// isLong reports whether text may need more than noteLines lines.
func isLong(text string) bool {
	if utf8.RuneCountInString(text) > noteLongRunes {
		return true
	}
	lines := 1
	for _, r := range text {
		if r == '\n' {
			lines++
		}
	}
	return lines > noteLines
}

// sameSnapshot reports whether two views share a slice snapshot, in O(1). The model rebuilds
// Rows only when something a row shows changed and replaces Messages only with a new load, so
// a shared snapshot means that part is untouched.
func sameSnapshot[T any](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0]
}

// sameDetail reports whether two details show the same thing, in O(1).
func sameDetail(a, b Detail) bool {
	return a.ID == b.ID && a.State == b.State && a.Archived == b.Archived && a.Title == b.Title &&
		a.Started.Equal(b.Started) && a.Updated.Equal(b.Updated) && a.Err == b.Err &&
		sameSnapshot(a.Messages, b.Messages)
}

// sameOrder reports whether rows lists exactly ids, in order: then rows update in place.
func sameOrder(rows []Row, ids []string) bool {
	if len(rows) != len(ids) {
		return false
	}
	for i, r := range rows {
		if r.ID != ids[i] {
			return false
		}
	}
	return true
}

// tailFrom reports how many of next's messages are already shown: all of shown, when shown is
// an unchanged prefix of next. Then only next[n:] is appended; otherwise the transcript is
// rebuilt.
func tailFrom(shown, next []core.Message) (n int, ok bool) {
	if len(shown) > len(next) {
		return 0, false
	}
	for i := range shown {
		if !sameMessage(shown[i], next[i]) {
			return 0, false
		}
	}
	return len(shown), true
}

func sameMessage(a, b core.Message) bool {
	if a.Role != b.Role || a.Text != b.Text || !a.At.Equal(b.At) || (a.Step == nil) != (b.Step == nil) {
		return false
	}
	if a.Step == nil {
		return true
	}
	x, y := *a.Step, *b.Step
	if (x.Target == nil) != (y.Target == nil) || (x.Target != nil && *x.Target != *y.Target) {
		return false
	}
	return x.ID == y.ID && x.Tool == y.Tool && x.Title == y.Title && x.Detail == y.Detail &&
		x.Status == y.Status && x.Error == y.Error && x.Start.Equal(y.Start) && x.End.Equal(y.End)
}

// atBottom reports whether a scrolled view shows its end, within one pixel.
func atBottom(value, upper, page float64) bool {
	return value+page >= upper-1
}

// listNotice is what the notice over the list says, if anything. A partial list keeps its
// rows and says so; a list that failed outright says it in place of the rows instead.
func listNotice(v View) (title, reason string) {
	if v.ListNotice == "" || v.List == ListFailed {
		return "", ""
	}
	return copybook.Text(copybook.ConversationsPartial), v.ListNotice
}
