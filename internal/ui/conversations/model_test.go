package conversations

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/core/fake"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
)

func TestInitialSelectionPrefersCurrentByID(t *testing.T) {
	// The active conversation is the second row: position means nothing.
	h := newHarness(t, "b")
	v := h.loaded()
	if rowIDs(v) != "a,b,c" {
		t.Fatalf("history order = %s, want the controller's order a,b,c", rowIDs(v))
	}
	if v.SelectedID != "b" || v.Detail.State != DetailReady || v.Detail.Archived {
		t.Fatalf("view = %+v, want the current conversation open and not archived", v)
	}
	for _, r := range v.Rows {
		if r.Current != (r.ID == "b") || r.Selected != (r.ID == "b") {
			t.Fatalf("row %+v: only b is current and selected", r)
		}
	}
	if len(v.Detail.Messages) != 3 {
		t.Fatalf("detail messages = %d, want 3", len(v.Detail.Messages))
	}
}

func TestInitialSelectionFallsBackToNewestNotFirst(t *testing.T) {
	h := newHarness(t, "gone")
	h.src.list = []core.ConversationInfo{info("old", "Old", 3*time.Hour), info("new", "New", time.Minute), info("mid", "Mid", time.Hour)}
	h.src.convs["new"] = conv("new", "New")
	v := h.loaded()
	if v.SelectedID != "new" || !v.Detail.Archived {
		t.Fatalf("selected %q archived=%v, want the newest, archived", v.SelectedID, v.Detail.Archived)
	}
}

func TestEmptyAndPartialLists(t *testing.T) {
	h := newHarness(t, "")
	h.src.list, h.src.listErr = nil, nil
	if v := h.loaded(); v.List != ListEmpty || v.ListNotice != "" || v.Detail.State != DetailNone {
		t.Fatalf("empty list view = %+v", v)
	}

	h.src.list = []core.ConversationInfo{info("a", "Newest", 0)}
	h.src.listErr = errors.New("some saved conversations couldn't be read and are left out")
	v := h.loaded()
	if v.List != ListReady || rowIDs(v) != "a" || !strings.Contains(v.ListNotice, "couldn't be read") {
		t.Fatalf("partial list view = %+v, want the valid row and a notice", v)
	}
	if v.SelectedID != "a" || v.Detail.State != DetailReady {
		t.Fatalf("partial list left nothing selected: %+v", v)
	}

	h.src.list = nil
	if v := h.loaded(); v.List != ListFailed || v.ListNotice == "" || v.SelectedID != "" {
		t.Fatalf("unreadable-only view = %+v", v)
	}

	h.src.listErr = nil
	if v := h.loaded(); v.List != ListEmpty || v.ListNotice != "" {
		t.Fatalf("recovered view = %+v, want the list notice cleared", v)
	}
}

func TestSelectIsImmediateAndStaleDetailRepliesAreIgnored(t *testing.T) {
	h := newHarness(t, "")
	h.loaded() // opens "a"
	h.src.calls = nil

	if !h.m.Select("b") {
		t.Fatal("Select(b) refused")
	}
	v := h.m.View()
	if v.SelectedID != "b" || v.Detail.ID != "b" || v.Detail.State != DetailLoading || len(v.Detail.Messages) != 0 {
		t.Fatalf("after press: %+v, want b selected and loading with nothing from a", v.Detail)
	}
	if !v.Rows[1].Selected || v.Rows[0].Selected {
		t.Fatalf("row selection = %+v", v.Rows)
	}

	// c is pressed while b's read is in flight: no second read is started, and b's reply is dropped.
	h.m.Select("c")
	if len(h.workers) != 1 {
		t.Fatalf("%d workers queued, want exactly the one in flight", len(h.workers))
	}
	h.runWorkers()
	h.deliver()
	if v := h.m.View(); v.Detail.ID != "c" || v.Detail.State != DetailLoading || len(v.Detail.Messages) != 0 {
		t.Fatalf("b's reply leaked into c: %+v", v.Detail)
	}
	h.settle()
	v = h.m.View()
	if v.Detail.State != DetailReady || v.Detail.Messages[2].Text != "Done: c" {
		t.Fatalf("detail = %+v, want c's messages", v.Detail)
	}
	if got := h.src.count("load:b") + h.src.count("load:c"); got != 2 {
		t.Fatalf("loads = %d, want 2", got)
	}
	if h.src.has("new") || h.src.has("delete") {
		t.Fatalf("reading changed the session: %v", h.src.calls)
	}
}

func TestSelectUnknownAndRetryFailedLoad(t *testing.T) {
	h := newHarness(t, "")
	h.loaded()
	if h.m.Select("nope") || h.m.Select("") {
		t.Fatal("selected a row that is not listed")
	}
	delete(h.src.convs, "b")
	h.m.Select("b")
	h.settle()
	if v := h.m.View(); v.Detail.State != DetailFailed || v.Detail.Err != "no such conversation" || len(v.Detail.Messages) != 0 {
		t.Fatalf("failed detail = %+v", v.Detail)
	}
	h.src.convs["b"] = conv("b", "Middle")
	h.m.Select("b") // pressing the row again retries
	h.settle()
	if v := h.m.View(); v.Detail.State != DetailReady || v.Detail.Err != "" {
		t.Fatalf("retried detail = %+v", v.Detail)
	}
}

func TestTwoStepDeleteGuardedByExactID(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()

	if h.m.RequestDelete("b") {
		t.Fatal("armed a delete for a row that is not selected")
	}
	h.m.Select("b")
	if !h.m.RequestDelete("b") || h.m.View().Delete.ArmedID != "b" {
		t.Fatal("RequestDelete(b) did not arm")
	}
	if h.m.ConfirmDelete("a") || h.m.ConfirmDelete("") || h.src.has("delete") {
		t.Fatal("confirmed a different id")
	}
	h.m.Select("c") // changing the selection cancels the question
	if h.m.View().Delete.ArmedID != "" || h.m.ConfirmDelete("b") || h.src.has("delete") {
		t.Fatal("selection change did not cancel the confirmation")
	}
	h.m.RequestDelete("c")
	h.m.CancelDelete()
	if h.m.ConfirmDelete("c") {
		t.Fatal("confirmed after cancel")
	}
	h.settle()

	h.m.RequestDelete("c")
	if !h.m.ConfirmDelete("c") {
		t.Fatal("ConfirmDelete(c) refused")
	}
	v := h.m.View()
	if v.Delete.PendingID != "c" || v.Delete.ArmedID != "" || !v.Rows[2].Deleting {
		t.Fatalf("pending view = %+v", v.Delete)
	}
	if h.m.ConfirmDelete("c") || h.m.RequestDelete("c") || h.m.Select("c") {
		t.Fatal("repeated delete or select accepted while pending")
	}
	h.settle()
	v = h.m.View()
	if rowIDs(v) != "a,b" || v.SelectedID != "" || v.Detail.State != DetailNone || v.Delete.PendingID != "" {
		t.Fatalf("after delete: rows %s selected %q detail %+v", rowIDs(v), v.SelectedID, v.Detail)
	}
	if h.src.count("delete:c") != 1 {
		t.Fatalf("delete calls = %d, want 1", h.src.count("delete:c"))
	}
	if v.Notice != "" {
		t.Fatalf("notice after a good delete = %q", v.Notice)
	}
}

func TestRejectedDeleteKeepsRowAndNoticeSurvivesRefresh(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded() // a is current and selected
	reason := "fazai is working in this conversation; cancel it first"
	h.src.delErr = errors.New(reason)
	h.m.RequestDelete("a")
	h.m.ConfirmDelete("a")
	h.settle()
	v := h.m.View()
	if !hasRow(v, "a") || v.Rows[0].Deleting || v.SelectedID != "a" || v.Detail.State != DetailReady {
		t.Fatalf("rejected delete lost the row or selection: %+v", v)
	}
	// The copy belongs to the copybook; the model only passes the title and the backend's reason.
	if want := copybook.HistoryDeleteFailed("Newest", reason); v.Notice != want || want == "" {
		t.Fatalf("notice = %q, want %q", v.Notice, want)
	}
	h.loaded() // a refresh must not wipe the error
	if h.m.View().Notice != v.Notice {
		t.Fatalf("refresh cleared the notice: %q", h.m.View().Notice)
	}
	h.m.DismissNotice()
	if h.m.View().Notice != "" {
		t.Fatal("DismissNotice did not clear")
	}
}

func TestAsyncDiskFailureBringsEntryBackOnNotice(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	h.m.Select("b")
	h.settle()
	h.m.RequestDelete("b")
	h.m.ConfirmDelete("b")
	h.settle()
	if hasRow(h.m.View(), "b") {
		t.Fatal("b still listed after delete")
	}

	// An unrelated notice (takeover is off, say) refreshes quietly.
	h.m.Apply(core.Event{Kind: core.EvNotice, Text: "Takeover is off"})
	h.settle()
	if v := h.m.View(); v.Notice != "" || hasRow(v, "b") {
		t.Fatalf("unrelated notice produced %+v", v)
	}

	// The store couldn't remove the file: it lists b again and publishes a notice.
	h.src.restore(info("b", "Middle", time.Hour))
	h.m.Apply(core.Event{Kind: core.EvNotice, Text: "Couldn't delete Middle from disk"})
	h.settle()
	v := h.m.View()
	if want := copybook.HistoryRestored("Middle"); !hasRow(v, "b") || v.Notice != want || want == "" {
		t.Fatalf("restored view: rows %s notice %q, want %q", rowIDs(v), v.Notice, want)
	}
	if v.SelectedID != "" {
		t.Fatalf("restored entry stole the selection: %q", v.SelectedID)
	}
}

func TestListReplyOlderThanDeleteDoesNotResurrectRow(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	h.m.Select("c")
	h.settle()

	h.m.Refresh()
	h.runWorkers() // the list read has seen c; its reply is held back
	if len(h.replies) == 0 {
		t.Fatal("expected a held reply")
	}
	old := h.replies
	h.replies = nil

	h.m.RequestDelete("c")
	h.m.ConfirmDelete("c")
	h.runWorkers() // the delete runs
	h.deliver()    // its answer comes first: c is gone
	if v := h.m.View(); hasRow(v, "c") || v.SelectedID != "" {
		t.Fatalf("c still shown after the delete answered: %+v", v)
	}
	for _, f := range old {
		f() // now the list that saw c arrives, before any new read has answered
	}
	if v := h.m.View(); hasRow(v, "c") || v.SelectedID != "" || v.Detail.State != DetailNone {
		t.Fatalf("an old list brought the deleted row back: %+v", v)
	}
	if len(h.workers) != 1 {
		t.Fatalf("%d workers queued, want one fresh list read", len(h.workers))
	}
	h.settle()
	if v := h.m.View(); hasRow(v, "c") || v.SelectedID != "" {
		t.Fatalf("deleted row came back after the refetch: %+v", v)
	}
}

func TestStreamingDoesNotReadAndBurstsCoalesce(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	lists, loads := h.src.count("list"), h.src.count("load:a")

	for i := 0; i < 200; i++ {
		h.m.Apply(core.Event{Kind: core.EvAssistantDelta, Conversation: "a", Text: "x"})
		h.m.Apply(core.Event{Kind: core.EvPartial, Text: "x"})
		h.m.Apply(core.Event{Kind: core.EvLevel, Level: .5})
		h.m.Apply(core.Event{Kind: core.EvStepStarted, Conversation: "a"})
		h.m.Apply(core.Event{Kind: core.EvState, State: core.StateActing})
	}
	if len(h.workers) != 0 || h.src.count("list") != lists {
		t.Fatalf("streaming events started reads: %d workers", len(h.workers))
	}

	h.m.Apply(core.Event{Kind: core.EvUserMessage, Conversation: "a", Text: "hi"})
	for i := 0; i < 100; i++ {
		h.m.Apply(core.Event{Kind: core.EvStepFinished, Conversation: "a", Step: &core.Step{ID: "s"}})
		h.m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "a", Text: "ok"})
	}
	if len(h.workers) != 2 { // one list read and one detail read
		t.Fatalf("%d workers in flight, want 2", len(h.workers))
	}
	h.settle()
	if got := h.src.count("list") - lists; got != 2 {
		t.Fatalf("list reads = %d, want one plus one rerun", got)
	}
	if got := h.src.count("load:a") - loads; got != 2 {
		t.Fatalf("detail reads = %d, want one plus one rerun", got)
	}
	h.m.Apply(core.Event{Kind: core.EvTurnDone, Conversation: "a", Usage: &core.Usage{}})
	h.settle()
	if got := h.src.count("list") - lists; got != 3 {
		t.Fatalf("TurnDone did not refresh: %d reads", got)
	}
}

func TestLiveEventsReloadOnlyTheCurrentConversation(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	h.m.Select("c") // archived
	h.settle()
	loads := h.src.count("load:c")

	h.m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "a", Text: "ok"})
	h.settle()
	if h.src.count("load:c") != loads || h.src.count("load:a") != 1 {
		t.Fatalf("archived detail was reloaded: %v", h.src.calls)
	}

	h.m.Select("a")
	h.settle()
	h.src.convs["a"] = func() core.Conversation {
		c := conv("a", "Newest")
		c.Messages = append(c.Messages, core.Message{Role: core.RoleAssistant, Text: "later"})
		return c
	}()
	h.m.Apply(core.Event{Kind: core.EvAssistantMessage, Conversation: "a"})
	h.settle()
	if v := h.m.View(); len(v.Detail.Messages) != 4 || v.Detail.Archived {
		t.Fatalf("current detail did not follow the conversation: %+v", v.Detail)
	}
}

func TestResetArchivesSelectedWithoutSwitchingSession(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	loads := h.src.count("load:a")

	h.m.Apply(core.Event{Kind: core.EvConversationReset, Conversation: "n1"})
	v := h.m.View()
	if v.CurrentID != "n1" || !v.Detail.Archived || v.SelectedID != "a" || v.Rows[0].Current {
		t.Fatalf("after reset: %+v", v)
	}
	h.settle()
	if h.src.count("load:a") != loads {
		t.Fatal("reset reloaded an archived conversation")
	}
	if h.src.has("new") {
		t.Fatal("the model started a conversation on its own")
	}

	h.m.NewConversation()
	h.settle()
	if h.src.count("new") != 1 {
		t.Fatalf("NewConversation calls = %d", h.src.count("new"))
	}
}

func TestCloseDropsLateResults(t *testing.T) {
	h := newHarness(t, "")
	h.m.Refresh()
	h.runWorkers() // the reply is on its way
	notified := h.notifies
	h.m.Close()
	h.deliver()
	if v := h.m.View(); v.List != ListLoading || len(v.Rows) != 0 {
		t.Fatalf("late reply changed a closed model: %+v", v)
	}
	if h.notifies != notified {
		t.Fatal("Notify ran after Close")
	}
	h.m.Refresh()
	h.m.Apply(core.Event{Kind: core.EvUserMessage})
	h.m.NewConversation()
	if h.m.Select("a") || len(h.workers) != 0 || h.src.has("new") {
		t.Fatal("a closed model did work")
	}
}

func TestViewsAreImmutableSnapshots(t *testing.T) {
	h := newHarness(t, "a")
	v1 := h.loaded()
	again := h.m.View()
	if &v1.Rows[0] != &again.Rows[0] || &v1.Detail.Messages[0] != &again.Detail.Messages[0] {
		t.Fatal("an unchanged model copied its view")
	}
	h.m.Select("b")
	h.settle()
	v2 := h.m.View()
	if v1.SelectedID != "a" || !v1.Rows[0].Selected || v1.Rows[1].Selected || v1.Detail.Messages[2].Text != "Done: a" {
		t.Fatalf("old snapshot changed: %+v", v1)
	}
	if v2.SelectedID != "b" || v2.Detail.Messages[2].Text != "Done: b" {
		t.Fatalf("new snapshot = %+v", v2)
	}
}

func TestNotifyOnlyWhenViewChanges(t *testing.T) {
	h := newHarness(t, "a")
	h.loaded()
	n := h.notifies
	if n == 0 {
		t.Fatal("Notify never ran")
	}
	h.m.Apply(core.Event{Kind: core.EvAssistantDelta, Text: "x"})
	h.m.CancelDelete()
	if h.notifies != n {
		t.Fatalf("no-op calls notified %d times", h.notifies-n)
	}
	h.m.Select("b")
	if h.notifies != n+1 {
		t.Fatalf("Select notified %d times, want 1", h.notifies-n)
	}
}

// The tests below use real goroutines: workers run concurrently and replies reach the "main
// thread" (the test goroutine) through a channel. Run with -race.

type pump struct {
	ch   chan func()
	done chan struct{}
}

func newPump(t *testing.T) *pump {
	p := &pump{ch: make(chan func()), done: make(chan struct{})}
	t.Cleanup(func() { close(p.done) })
	return p
}

func (p *pump) post(f func()) bool {
	select {
	case p.ch <- f:
		return true
	case <-p.done:
		return false
	}
}

func (p *pump) until(t *testing.T, m *Model, ok func(View) bool) View {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for !ok(m.View()) {
		select {
		case f := <-p.ch:
			f()
		case <-timer.C:
			t.Fatalf("condition not reached; view = %+v", m.View())
		}
	}
	return m.View()
}

func TestGoroutinesWithFakeSource(t *testing.T) {
	src := newSource()
	p := newPump(t)
	m := NewModel(src, Options{Post: p.post, CurrentID: "b"})
	defer m.Close()

	m.Refresh()
	v := p.until(t, m, func(v View) bool { return v.Detail.State == DetailReady })
	if v.SelectedID != "b" || rowIDs(v) != "a,b,c" {
		t.Fatalf("view = %+v", v)
	}
	for i := 0; i < 20; i++ { // rapid presses: the last one wins
		m.Select([]string{"a", "b", "c"}[i%3])
	}
	m.Select("c")
	v = p.until(t, m, func(v View) bool { return v.Detail.ID == "c" && v.Detail.State == DetailReady })
	if v.Detail.Messages[2].Text != "Done: c" {
		t.Fatalf("detail = %+v", v.Detail)
	}
	m.RequestDelete("c")
	m.ConfirmDelete("c")
	v = p.until(t, m, func(v View) bool { return !hasRow(v, "c") && v.Delete.PendingID == "" })
	if v.SelectedID != "" || src.count("delete:c") != 1 {
		t.Fatalf("after delete: %+v", v)
	}
}

func TestGoroutinesWithCoreFake(t *testing.T) {
	ctl := fake.New()
	ctl.Speed = 0
	p := newPump(t)
	m := NewModel(ctl, Options{Post: p.post, CurrentID: ctl.Status().Conversation.ID})
	defer m.Close()

	m.Refresh()
	v := p.until(t, m, func(v View) bool { return v.Detail.State == DetailReady })
	if v.SelectedID != "demo-0" || !v.Detail.Archived || len(v.Detail.Messages) != 3 {
		t.Fatalf("view = %+v", v)
	}
	if got := ctl.Status().Conversation.ID; got != "demo-1" {
		t.Fatalf("reading switched the active conversation to %q", got)
	}

	// demo-0 is archived history, so the fake deletes it.
	m.RequestDelete("demo-0")
	m.ConfirmDelete("demo-0")
	v = p.until(t, m, func(v View) bool { return !hasRow(v, "demo-0") && v.Delete.PendingID == "" })
	if v.List != ListEmpty || v.SelectedID != "" {
		t.Fatalf("after delete: %+v", v)
	}
}
