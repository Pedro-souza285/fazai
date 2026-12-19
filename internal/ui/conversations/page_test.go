package conversations

import (
	"strings"
	"testing"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// The page's GTK-free decisions. The widgets that apply them are covered by
// TestLiveConversations.

func TestLayoutThresholdFromTokens(t *testing.T) {
	if want := style.SidebarW + style.SectionGap + 1 + 2*style.Gutter + 22*style.TypeBody.Size; splitMinW != want {
		t.Fatalf("splitMinW = %d, want %d from the tokens", splitMinW, want)
	}
	// The window's 540 content width reads one pane at a time; the live harness's 600-wide
	// panel is wide enough for both.
	for _, c := range []struct {
		w        int
		cur, out layout
	}{
		{540, layoutSplit, layoutCompact},
		{600, layoutCompact, layoutSplit},
		{splitMinW, layoutCompact, layoutSplit},
		{splitMinW - 1, layoutSplit, layoutCompact},
		{0, layoutSplit, layoutSplit}, // unallocated: keep
		{0, layoutCompact, layoutCompact},
		{-1, layoutSplit, layoutSplit},
	} {
		if got := layoutFor(c.w, c.cur); got != c.out {
			t.Errorf("layoutFor(%d, %v) = %v, want %v", c.w, c.cur, got, c.out)
		}
	}
	if listPaneW+1+readingMinW != splitMinW || readingMinW <= 2*style.Gutter {
		t.Fatalf("panes don't add up: list %d + 1 + reading %d != %d", listPaneW, readingMinW, splitMinW)
	}
}

func TestRowLabels(t *testing.T) {
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	cases := []struct {
		row   Row
		title string
		meta  string
		busy  bool
	}{
		{Row{ID: "a", Title: "Star fazai", Current: true, Turns: 2, Updated: now}, "Star fazai", "Current conversation · 2 turns", false},
		{Row{ID: "b", Title: "Old", Turns: 1, Updated: now.Add(-3 * time.Hour)}, "Old", "12:00 · 1 turn", false},
		{Row{ID: "c", Title: "", Updated: now.AddDate(0, 0, -1)}, "Untitled conversation", "Yesterday 15:00", false},
		{Row{ID: "d", Title: "Gone", Turns: 4, Deleting: true, Current: true}, "Gone", "Deleting…", true},
	}
	for _, c := range cases {
		got := rowLabels(c.row, now)
		if got.title != c.title || got.meta != c.meta || got.busy != c.busy {
			t.Errorf("rowLabels(%+v) = %+v, want %q %q busy=%v", c.row, got, c.title, c.meta, c.busy)
		}
	}
}

func TestDetailMetaSaysCurrentOrArchived(t *testing.T) {
	now := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)
	started := time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)
	if got := detailMeta(Detail{ID: "a", Started: started}, now); got != "Current conversation · Started Dec 17" {
		t.Errorf("current meta = %q", got)
	}
	if got := detailMeta(Detail{ID: "a", Archived: true}, now); got != "Archived" {
		t.Errorf("archived meta without a start = %q", got)
	}
}

func TestStepLabels(t *testing.T) {
	unbroken := strings.Repeat("x", noteLongRunes+1)
	cases := []struct {
		name string
		step *core.Step
		want stepText
	}{
		{"done with detail", &core.Step{Tool: "type_text", Title: "Typing", Detail: "hello", Status: core.StepOK},
			stepText{title: "Typing", outcome: "Done", note: "hello"}},
		{"failed shows the error", &core.Step{Title: "Clicking", Detail: "ignored", Error: "button: not found", Status: core.StepFailed},
			stepText{title: "Clicking", outcome: "Failed", note: "button: not found", failed: true}},
		{"failed without error keeps detail", &core.Step{Title: "Run", Detail: "ls", Status: core.StepFailed},
			stepText{title: "Run", outcome: "Failed", note: "ls"}},
		{"denied", &core.Step{Title: "Run", Status: core.StepDenied}, stepText{title: "Run", outcome: "Denied"}},
		{"saved while running", &core.Step{Title: "Look", Status: core.StepRunning}, stepText{title: "Look", outcome: "Didn't finish"}},
		{"tool when untitled", &core.Step{Tool: "screenshot", Status: core.StepOK}, stepText{title: "screenshot", outcome: "Done"}},
		{"unbroken long error", &core.Step{Title: "Run", Error: unbroken, Status: core.StepFailed},
			stepText{title: "Run", outcome: "Failed", note: unbroken, failed: true, long: true}},
		{"three lines", &core.Step{Title: "Run", Detail: "a\nb\nc", Status: core.StepOK},
			stepText{title: "Run", outcome: "Done", note: "a\nb\nc", long: true}},
		{"nil step", nil, stepText{title: "Didn't finish"}},
	}
	for _, c := range cases {
		if got := stepLabels(c.step); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
	if isLong(strings.Repeat("x", noteLongRunes)) || isLong("a\nb") {
		t.Error("a note within noteLines is long")
	}
}

func TestTailFromAppendsOnlyAnUnchangedPrefix(t *testing.T) {
	at := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	step := func(st core.StepStatus) *core.Step {
		return &core.Step{ID: "s", Title: "Click", Status: st, Target: &desktop.Point{X: 1, Y: 2}}
	}
	shown := []core.Message{{Role: core.RoleUser, Text: "hi", At: at}, {Role: core.RoleStep, Step: step(core.StepOK)}}
	grown := append(append([]core.Message(nil), shown...), core.Message{Role: core.RoleAssistant, Text: "done", At: at})
	// A fresh load has new pointers for the same content: still an unchanged prefix.
	grown[1].Step = step(core.StepOK)
	if n, ok := tailFrom(shown, grown); !ok || n != 2 {
		t.Fatalf("grown: %d %v, want 2 true", n, ok)
	}
	if n, ok := tailFrom(shown, shown); !ok || n != 2 {
		t.Fatalf("same: %d %v, want 2 true", n, ok)
	}
	if n, ok := tailFrom(nil, grown); !ok || n != 0 {
		t.Fatalf("nothing shown: %d %v", n, ok)
	}
	changed := append([]core.Message(nil), grown...)
	changed[1].Step = step(core.StepFailed)
	if _, ok := tailFrom(shown, changed); ok {
		t.Fatal("a changed step outcome was taken for an append")
	}
	moved := append([]core.Message(nil), grown...)
	moved[1].Step = &core.Step{ID: "s", Title: "Click", Status: core.StepOK, Target: &desktop.Point{X: 9, Y: 2}}
	if _, ok := tailFrom(shown, moved); ok {
		t.Fatal("a changed step target was taken for an append")
	}
	if _, ok := tailFrom(grown, shown); ok {
		t.Fatal("a shorter conversation was taken for an append")
	}
	edited := append([]core.Message(nil), grown...)
	edited[0].Text = "hello"
	if _, ok := tailFrom(shown, edited); ok {
		t.Fatal("an edited earlier message was taken for an append")
	}
}

func TestSnapshotIdentityIsConstantTime(t *testing.T) {
	a := []Row{{ID: "x"}, {ID: "y"}}
	b := append([]Row(nil), a...) // equal content, different snapshot
	if !sameSnapshot(a, a) || sameSnapshot(a, b) || sameSnapshot(a, a[:1]) || !sameSnapshot[Row](nil, []Row{}) {
		t.Fatal("sameSnapshot compares identity and length only")
	}
	d := Detail{ID: "x", State: DetailReady, Messages: []core.Message{{Text: "a"}}}
	e := d
	if !sameDetail(d, e) {
		t.Fatal("a copied detail with the same snapshot differs")
	}
	e.Messages = append([]core.Message(nil), d.Messages...)
	if sameDetail(d, e) {
		t.Fatal("a new messages snapshot was taken for the same")
	}
	e = d
	e.Archived = true
	if sameDetail(d, e) {
		t.Fatal("archiving went unnoticed")
	}
}

func TestSameOrderAndAtBottom(t *testing.T) {
	rows := []Row{{ID: "a"}, {ID: "b"}}
	if !sameOrder(rows, []string{"a", "b"}) || sameOrder(rows, []string{"b", "a"}) || sameOrder(rows, []string{"a"}) {
		t.Fatal("sameOrder")
	}
	if !atBottom(600, 1000, 400) || !atBottom(599.5, 1000, 400) || atBottom(500, 1000, 400) || !atBottom(0, 300, 400) {
		t.Fatal("atBottom")
	}
}

func TestListNoticeKeepsPartialRows(t *testing.T) {
	title, reason := listNotice(View{List: ListReady, Rows: []Row{{ID: "a"}}, ListNotice: "bad.json: unexpected EOF"})
	if title != copybook.Text(copybook.ConversationsPartial) || reason != "bad.json: unexpected EOF" {
		t.Fatalf("partial = %q %q", title, reason)
	}
	if title, _ := listNotice(View{List: ListFailed, ListNotice: "denied"}); title != "" {
		t.Fatal("a failed list repeats its reason as a notice")
	}
	if title, _ := listNotice(View{List: ListReady}); title != "" {
		t.Fatal("notice without a reason")
	}
}

func TestConversationsCopy(t *testing.T) {
	loc := time.FixedZone("BRT", -3*3600)
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, loc)
	for _, c := range []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 12, 19, 0, 0, 0, 0, loc), "00:00"},
		{time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC), "09:30"}, // shown in now's zone
		{time.Date(2026, 12, 18, 23, 59, 0, 0, loc), "Yesterday 23:59"},
		{time.Date(2026, 12, 17, 23, 59, 0, 0, loc), "Dec 17"},
		{time.Date(2025, 12, 19, 9, 0, 0, 0, loc), "Dec 19, 2025"},
		{time.Time{}, ""},
	} {
		if got := copybook.ConversationsWhen(c.at, now); got != c.want {
			t.Errorf("When(%v) = %q, want %q", c.at, got, c.want)
		}
	}
	if copybook.ConversationsTurns(0) != "" || copybook.ConversationsTurns(1) != "1 turn" || copybook.ConversationsTurns(3) != "3 turns" {
		t.Error("turn counts")
	}
	if got := copybook.ConversationsJoin("", "a", "", "b"); got != "a · b" {
		t.Errorf("join = %q", got)
	}
	// The user's own words keep their punctuation.
	if got := copybook.ConversationsConfirmDelete(`Say "hi": now!`); got != "Delete “Say \"hi\": now!”? This can't be undone." {
		t.Errorf("confirm = %q", got)
	}
	if got := copybook.ConversationsConfirmDelete(""); got != "Delete this conversation? This can't be undone." {
		t.Errorf("untitled confirm = %q", got)
	}
	for _, k := range []copybook.Key{copybook.ConversationsTitle, copybook.ConversationsNew, copybook.ConversationsLoading,
		copybook.ConversationsOpening, copybook.ConversationsDeleting, copybook.ConversationsEmptyHint} {
		s := copybook.Text(k)
		if s == "" || strings.Contains(s, "!") || strings.Contains(s, "...") {
			t.Errorf("copy %q breaks the copy rules", s)
		}
	}
}
