package conversations

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

// A reply for "a" that was requested before the selection left and came back is stale even though
// its id matches: a newer read of "a" is already owed.
func TestStaleDetailForSameIDAfterABAIsIgnored(t *testing.T) {
	h := newHarness(t, "")
	h.loaded() // a is open
	h.m.Select("b")
	h.settle()

	h.m.Select("a")
	h.runWorkers() // the first read of a has run; its reply is held back
	old := h.replies
	h.replies = nil

	h.m.Select("b")
	h.m.Select("a")
	newer := conv("a", "Newest")
	newer.Messages = append(newer.Messages, core.Message{Role: core.RoleAssistant, Text: "later"})
	h.src.convs["a"] = newer

	for _, f := range old {
		f()
	}
	if v := h.m.View(); v.Detail.State != DetailLoading || len(v.Detail.Messages) != 0 {
		t.Fatalf("the old read of a was shown: %+v", v.Detail)
	}
	h.settle()
	if v := h.m.View(); v.Detail.State != DetailReady || len(v.Detail.Messages) != 4 {
		t.Fatalf("detail = %+v, want the newer read of a", v.Detail)
	}
	if got := h.src.count("load:a"); got != 3 { // opened, first A, second A
		t.Fatalf("reads of a = %d, want 3", got)
	}
}

// After a reset, a late terminal event of the old conversation must not make it current again.
func TestLateOldConversationEventDoesNotRollBackCurrent(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	h.m.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "n1"})
	h.settle()
	loads := h.src.count("load:a")

	h.m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "a", Text: "late"})
	h.m.Apply(core.Event{Kind: core.EvStepFinished, Conversation: "a", Step: &core.Step{ID: "s"}})
	h.m.Apply(core.Event{Kind: core.EvTurnDone, Conversation: "a", Usage: &core.Usage{}})
	h.settle()
	v := h.m.View()
	if v.CurrentID != "n1" || !v.Detail.Archived || v.Rows[0].Current {
		t.Fatalf("late event rolled current back: %+v", v)
	}
	if h.src.count("load:a") != loads {
		t.Fatal("late event reloaded an archived conversation")
	}
}

// A model that doesn't know the active conversation learns it from the first event.
func TestUnknownCurrentIsLearnedFromEvents(t *testing.T) {
	h := newHarness(t, "")
	h.loaded()
	h.m.Apply(core.Event{Kind: core.EvUserMessage, Conversation: "b", Text: "hi"})
	if v := h.m.View(); v.CurrentID != "b" || !v.Rows[1].Current {
		t.Fatalf("current not learned: %+v", v)
	}
}

// Loading new messages into the open conversation changes the detail only: the rows, which are
// the same list, stay the very same snapshot.
func TestDetailOnlyChangeKeepsRowsSnapshot(t *testing.T) {
	h := newHarness(t, "a")
	v1 := h.loaded()
	newer := conv("a", "Newest")
	newer.Messages = append(newer.Messages, core.Message{Role: core.RoleAssistant, Text: "later"})
	h.src.convs["a"] = newer

	h.m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "a", Text: "later"})
	h.settle()
	v2 := h.m.View()
	if len(v2.Detail.Messages) != 4 {
		t.Fatalf("detail = %+v, want the new message", v2.Detail)
	}
	if &v1.Rows[0] != &v2.Rows[0] {
		t.Fatal("a detail-only change rebuilt the rows")
	}
}

// View only reads: after a change it is already built, so concurrent readers don't write. Under
// the race detector a lazily rebuilding View is reported here.
func TestViewIsAPureRead(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	h.m.Select("b") // changes the view; nobody has called View since
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if h.m.View().SelectedID != "b" {
					t.Error("view out of date")
					return
				}
			}
		}()
	}
	wg.Wait()
}

// Titles and diagnostics are shown as they are, colons and all.
func TestNoticesKeepTitleAndDiagnosticPunctuation(t *testing.T) {
	const title, reason = "Fix: the “bug” at 50%", "open /x: permission denied"
	h := newHarness(t, "a")
	h.src.list[0].Title = title
	h.loaded()
	h.src.delErr = errors.New(reason)
	h.m.RequestDelete("a")
	h.m.ConfirmDelete("a")
	h.settle()
	want := copybook.HistoryDeleteFailed(title, reason)
	if got := h.m.View().Notice; got != want || !strings.Contains(got, title) || !strings.Contains(got, reason) {
		t.Fatalf("notice = %q, want %q", got, want)
	}
}

// A delete the store failed to finish brings its entry back with a notice; reading any row, the
// restored one included, still works and starts nothing else.
func TestReadingAfterAsyncDeleteFailureIsIndependent(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	h.m.Select("b")
	h.settle()
	h.m.RequestDelete("b")
	h.m.ConfirmDelete("b")
	h.settle()
	h.src.restore(info("b", "Middle", time.Hour))
	h.m.Apply(core.Event{Kind: core.EvNotice, Text: "Couldn't delete Middle from disk"})
	h.settle()
	want := copybook.HistoryRestored("Middle")
	if got := h.m.View().Notice; got != want {
		t.Fatalf("notice = %q, want %q", got, want)
	}

	if !h.m.Select("c") {
		t.Fatal("an unaffected row could not be selected")
	}
	h.settle()
	if v := h.m.View(); v.Detail.State != DetailReady || v.Detail.ID != "c" || v.Detail.Messages[2].Text != "Done: c" || v.Notice != want {
		t.Fatalf("reading c: %+v", v)
	}
	if !h.m.Select("b") {
		t.Fatal("the restored row could not be selected")
	}
	h.settle()
	if v := h.m.View(); v.Detail.State != DetailReady || v.Detail.ID != "b" || !v.Detail.Archived || v.Detail.Messages[2].Text != "Done: b" {
		t.Fatalf("reading b: %+v", v)
	}
	if h.src.count("delete:b") != 1 || h.src.count("delete:c") != 0 || h.src.has("new") {
		t.Fatalf("reading changed the session: %v", h.src.calls)
	}
}
