package winhud

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// pageBounds are a 1080p desktop, an 800×600 console at 2× and a capsule so narrow that every
// button has its own row.
var pageBounds = []Bounds{{W: 1920, H: 1004}, {W: 400, H: 264}, {W: 200, H: 500}}

// reading drives a Composer as the painter and the loop do.
type reading struct {
	t *testing.T
	c *Composer
	v hudmodel.View
	b Bounds
	f *Frame
}

func read(t *testing.T, v hudmodel.View, m Measurer, b Bounds) *reading {
	t.Helper()
	r := &reading{t: t, c: newComposer(t, m), v: v, b: b}
	r.update()
	return r
}

func (r *reading) update() { r.f, _ = r.c.Update(r.v, r.b) }

// turn clicks Previous or Next and composes the page it leads to.
func (r *reading) turn(a Action) {
	r.t.Helper()
	b := mustButton(r.t, r.f, a)
	if !r.c.turnPage(b.Target) {
		r.t.Fatalf("page %d: %v refused", r.f.Page, a)
	}
	r.update()
}

// all reports every page on screen in turn and returns the frames as first shown.
func (r *reading) all() []*Frame {
	r.t.Helper()
	fs := []*Frame{r.f}
	for range 5000 {
		allow := r.c.presented(r.f)
		if _, ok := button(*r.f, ActionNext); !ok {
			if allow {
				r.update()
			}
			return fs
		}
		r.turn(ActionNext)
		fs = append(fs, r.f)
	}
	r.t.Fatal("the decision never ends")
	return nil
}

// lastTrue is the last n from 1 for which ok holds without a break, at most limit.
func lastTrue(t *testing.T, limit int, ok func(n int) bool) int {
	t.Helper()
	for n := 1; n <= limit; n++ {
		if !ok(n) {
			if n == 1 {
				t.Fatal("fixture: it does not even hold for 1")
			}
			return n - 1
		}
	}
	t.Fatalf("fixture: it still holds for %d", limit)
	return 0
}

// commandText joins the command lines of a decision's pages: a continuation carries on, any
// other line starts after a line break.
func commandText(fs []*Frame) string {
	var b strings.Builder
	first := true
	for _, f := range fs {
		if len(f.Fills) == 0 {
			continue
		}
		box, lh := f.Fills[0].Box, FontMono.Spec().Line
		slots := make([]Text, (box.H-2*boxPadY)/lh)
		for _, tx := range monoLines(*f) {
			slots[(tx.Box.Y-box.Y-boxPadY)/lh] = tx
		}
		for _, tx := range slots {
			if !first && !tx.Continued {
				b.WriteByte('\n')
			}
			first = false
			b.WriteString(tx.S)
		}
	}
	return b.String()
}

// drawnCommand is the command as it must read on screen.
func drawnCommand(s string) string {
	var b strings.Builder
	col := 0
	for _, r := range strings.ReplaceAll(s, "\r\n", "\n") {
		switch r {
		case '\n':
			col = 0
			b.WriteRune(r)
		case '\t':
			for ok := true; ok; ok = col%tabStop != 0 {
				b.WriteByte(' ')
				col++
			}
		default:
			col++
			b.WriteRune(r)
		}
	}
	return b.String()
}

func TestLongCommandsAreReadWholeAcrossPages(t *testing.T) {
	details := map[string]string{
		"one line past 2048": strings.Repeat("0123456789abcdef", 400),
		"many lines":         strings.Repeat("echo hi\n", 400) + "end",
		"spaces":             strings.Repeat("a  b   c    ", 400) + "  ",
		"tabs":               strings.Repeat("\ta\tbcd\tefghi", 400),
		"only tabs":          strings.Repeat("\t", 2500) + "x",
		"CRLF and blanks":    strings.Repeat("one\r\n\r\n\r\ntwo  \r\n", 300),
		"clusters":           strings.Repeat("ac\u0327a\u0303o-", 700),
		"trailing breaks":    strings.Repeat("y", 3000) + "\n\n",
	}
	for name, detail := range details {
		for _, b := range pageBounds {
			id := fmt.Sprintf("%s on %dx%d", name, b.W, b.H)
			m := &mono{}
			r := read(t, decisionView("Run a command", "Runs a command", detail), m, b)
			fs := r.all()
			if got, want := commandText(fs), drawnCommand(detail); got != want {
				t.Errorf("%s: %d pages read %d bytes, want %d", id, len(fs), len(got), len(want))
			}
			for i, f := range fs {
				checkFrame(t, fmt.Sprintf("%s page %d", id, i+1), *f, m)
				if f.Page != i+1 || !f.Complete || f.H != b.H {
					t.Errorf("%s: page %d says %d, complete %v, %d high", id, i+1, f.Page, f.Complete, f.H)
				}
				if allows(*f) {
					t.Errorf("%s: page %d offers Allow before it was on screen", id, i+1)
				}
				if d, ok := button(*f, ActionDeny); !ok || d.Target.ApprovalID != "q" {
					t.Errorf("%s: page %d has no Deny", id, i+1)
				}
				for _, tx := range f.Texts {
					if rs := []rune(tx.S); !clusterCut(append([]rune{'x'}, rs...), 1) {
						t.Errorf("%s: page %d splits a cluster at %q", id, i+1, tx.S)
					}
				}
			}
			if len(fs) < 2 || !allows(*r.f) {
				t.Errorf("%s: %d pages, Allow at the end %v", id, len(fs), allows(*r.f))
			}
		}
	}
}

// Breaks, blank lines, tabs and replaced characters read as written on one page and on many.
func TestExactLines(t *testing.T) {
	const in, want = "a  b\r\nc\rd\n\n\te\tf\n\u202ex\x1b[0m\n", "a  b\nc\ufffdd\n\n    e   f\n\ufffdx\ufffd[0m\n"
	for _, n := range []int{1, 200} { // 200 copies are well past maxRunes
		r := read(t, decisionView("Run", "", strings.Repeat(in, n)), &mono{}, Bounds{W: 1920, H: 1004})
		fs := r.all()
		if got := commandText(fs); got != strings.Repeat(want, n) {
			t.Errorf("%d copies on %d pages read %.80q, want copies of %q", n, len(fs), got, want)
		}
		if (len(fs) > 1) != (n > 1) || r.f.Complete || allows(*r.f) {
			t.Errorf("%d copies: %d pages, complete %v, Allow %v", n, len(fs), r.f.Complete, allows(*r.f))
		}
	}
}

// The localized review fixtures take several pages, but not endless ones, and read whole.
func TestLocalizedFixturesPageWhole(t *testing.T) {
	for name, v := range longDecisionViews() {
		for wname, work := range testWorkAreas {
			for _, dpi := range []int{96, 192} {
				r := read(t, v, &mono{}, mustScale(t, dpi).boundsIn(work))
				fs := r.all()
				t.Logf("%s@%s dpi %d: %d pages", name, wname, dpi, len(fs))
				if len(fs) < 2 || len(fs) > 60 {
					t.Errorf("%s@%s dpi %d: %d pages", name, wname, dpi, len(fs))
				}
				if commandText(fs) != drawnCommand(v.Approval.Detail) || !allows(*r.f) {
					t.Errorf("%s@%s dpi %d: the command is not whole, or Allow %v", name, wname, dpi, allows(*r.f))
				}
			}
		}
	}
}

func TestLongTitleAndRiskNeverHideTheCommand(t *testing.T) {
	title, risk := strings.Repeat("palavra ", 400), strings.Repeat("\n risco\t", 400)
	for _, b := range pageBounds {
		r := read(t, decisionView(title, risk, "rm -rf ./build"), &mono{}, b)
		fs := r.all()
		var words []string
		for _, f := range fs {
			for _, tx := range f.Texts {
				if tx.Continued && tx.Font != FontMono {
					t.Fatalf("prose line %q is marked as a wrapped command", tx.S)
				}
				if strings.HasPrefix(tx.S, "palavra") || strings.HasPrefix(tx.S, "risco") {
					words = append(words, strings.Fields(tx.S)...)
				}
			}
		}
		want := strings.Fields(title + risk)
		if strings.Join(words, " ") != strings.Join(want, " ") {
			t.Errorf("on %dx%d: %d words read, want %d", b.W, b.H, len(words), len(want))
		}
		if commandText(fs) != "rm -rf ./build" || !allows(*r.f) {
			t.Errorf("on %dx%d: command %q, Allow %v", b.W, b.H, commandText(fs), allows(*r.f))
		}
	}
}

// The panel grows to the work area before it pages.
func TestDecisionUsesTheWorkAreaThenPages(t *testing.T) {
	b := Bounds{W: 1920, H: 1004}
	lines := func(n int) hudmodel.View {
		return decisionView("Run", "", strings.TrimSuffix(strings.Repeat("ls\n", n), "\n"))
	}
	n := lastTrue(t, 200, func(n int) bool { return compose(lines(n), &mono{}, b).Page == 0 })
	f := compose(lines(n), &mono{}, b)
	if f.H > b.H || f.H <= b.H-FontMono.Spec().Line || !allows(f) {
		t.Errorf("%d lines on one page: %d of %d high, Allow %v", n, f.H, b.H, allows(f))
	}
	if shared := layout.Height(layout.Panel, 1<<20, b.H); f.H <= shared {
		t.Errorf("a decision is held to the shared panel height %d", shared)
	}
	if f := compose(lines(n+1), &mono{}, b); f.Page != 1 || f.H != b.H || allows(f) {
		t.Errorf("one more line: page %d, %d high, Allow %v", f.Page, f.H, allows(f))
	}
}

func TestAllowWaitsForEveryPage(t *testing.T) {
	r := read(t, decisionView("Run", "", strings.Repeat("echo hi\n", 40)), &mono{}, Bounds{W: 400, H: 264})
	next := mustButton(t, r.f, ActionNext).Target
	if _, ok := button(*r.f, ActionPrevious); ok {
		t.Error("the first page has Previous")
	}
	if r.c.turnPage(next) {
		t.Fatal("Next turned a page that was never on screen")
	}
	if f, changed := r.c.Update(r.v, r.b); changed || f != r.f {
		t.Fatal("a refused turn recomposed")
	}
	for i := 0; ; i++ {
		if i == 100 {
			t.Fatal("the decision never ends")
		}
		if r.c.presented(r.f) && allows(*r.f) {
			t.Fatal("Allow was there before its page was reported")
		}
		if _, ok := button(*r.f, ActionNext); !ok {
			break
		}
		r.turn(ActionNext)
		if allows(*r.f) {
			t.Fatalf("page %d composed with Allow", r.f.Page)
		}
	}
	last := r.f
	r.update()
	if r.f == last || !allows(*r.f) || allows(*last) {
		t.Fatalf("after the last page: Allow %v, on the earlier frame %v", allows(*r.f), allows(*last))
	}
	// The page did not change, so a press on Deny begun before Allow came still counts.
	if a, b := mustButton(t, last, ActionDeny), mustButton(t, r.f, ActionDeny); a.Target != b.Target || a.Box != b.Box {
		t.Errorf("Deny was rebound: %+v, then %+v", a, b)
	}
	if r.c.presented(r.f) || r.c.presented(last) {
		t.Error("a page seen again asks for another frame")
	}
	r.turn(ActionPrevious)
	if !allows(*r.f) || r.f.Page != last.Page-1 {
		t.Errorf("back on page %d of a decision read whole: Allow %v", r.f.Page, allows(*r.f))
	}
}

// Only the frame on screen counts as presented.
func TestStaleFramesAreNotPresented(t *testing.T) {
	r := read(t, decisionView("Run", "", strings.Repeat("echo hi\n", 40)), &mono{}, Bounds{W: 400, H: 264})
	first := r.f
	r.v.Notice = "Aviso"
	r.update()
	if r.c.presented(first) || r.c.presented(nil) || r.c.presented(&Frame{}) {
		t.Error("a frame that is not the current one was accepted")
	}
	if r.c.turnPage(mustButton(t, r.f, ActionNext).Target) {
		t.Error("an older frame's presentation opened the next page")
	}
}

// A refused Yolo toggle arrives as a notice while the question is up: it shows on every page of
// a decision that fills the work area, and on one that only just fits.
func TestNoticeShowsBesideAFullHeightDecision(t *testing.T) {
	const notice = "Yolo mode can be turned on when fazai is idle."
	for _, dpi := range []int{96, 192} {
		b := mustScale(t, dpi).boundsIn(testWorkAreas["800x600"])
		long := decisionView("Run", "Runs a command", strings.Repeat("echo hi\n", 120))
		r := read(t, long, &mono{}, b)
		r.all()
		if !allows(*r.f) {
			t.Fatal("fixture: never allowable")
		}
		old := mustButton(t, r.f, ActionAllow)
		r.v.Notice = notice
		r.update()
		// The pages are shorter now, so what was read no longer covers them.
		if r.f.Page != 1 || allows(*r.f) {
			t.Errorf("dpi %d: page %d, Allow %v after the notice took room", dpi, r.f.Page, allows(*r.f))
		}
		if got, ok := r.f.Resolve(old.Target, old.Box.X+1, old.Box.Y+1); ok {
			t.Errorf("dpi %d: an old press on Allow resolved to %+v", dpi, got)
		}
		fs := r.all()
		for _, f := range fs {
			checkFrame(t, fmt.Sprintf("dpi %d page %d", dpi, f.Page), *f, &mono{})
			if !hasText(*f, notice) || f.H != b.H {
				t.Errorf("dpi %d page %d: %d high, notice missing from %q", dpi, f.Page, f.H, texts(*f))
			}
		}
		if got := commandText(fs); got != long.Approval.Detail || !allows(*r.f) {
			t.Errorf("dpi %d: the command is not whole beside the notice, or Allow %v", dpi, allows(*r.f))
		}
		// The notice going away does not start the reader over.
		page := r.f.Page
		r.v.Notice = ""
		r.update()
		if r.f.Page != page || !allows(*r.f) {
			t.Errorf("dpi %d: the notice expired: page %d, Allow %v", dpi, r.f.Page, allows(*r.f))
		}

		// The longest decision that fits one page gives way to the notice too.
		one := func(n int) hudmodel.View { return decisionView("Run", "", strings.Repeat("ls\n", n)+"ls") }
		n := lastTrue(t, 200, func(n int) bool { return compose(one(n), &mono{}, b).Page == 0 })
		v := one(n)
		v.Notice = notice
		if f := compose(v, &mono{}, b); !hasText(f, notice) || f.Page != 1 || allows(f) {
			t.Errorf("dpi %d: a full page: page %d, Allow %v, %q", dpi, f.Page, allows(f), texts(f))
		}
		// With room to spare nothing is set aside: still one page with its Allow.
		v = one(0)
		v.Notice = notice
		if f := compose(v, &mono{}, b); !hasText(f, notice) || f.Page != 0 || !allows(f) {
			t.Errorf("dpi %d: a short decision: page %d, Allow %v, %q", dpi, f.Page, allows(f), texts(f))
		}
	}
	// Where each part has only just a line, the decision keeps the room.
	v := decisionView("Run", "", strings.Repeat("ls\n", 20))
	v.Notice = notice
	h := 1 + lastTrue(t, 400, func(h int) bool { return compose(v, &mono{}, Bounds{W: 400, H: h}).Page == 0 })
	if f := compose(v, &mono{}, Bounds{W: 400, H: h}); hasText(f, notice) || !f.Complete {
		t.Errorf("at %d high the notice displaced the decision: complete %v, %q", h, f.Complete, texts(f))
	}
}

// Where one page has a button, another page never has a different one.
func TestPageButtonsNeverTradePlaces(t *testing.T) {
	for _, b := range pageBounds {
		r := read(t, decisionView("Run", "", strings.Repeat("echo hi\n", 200)), &mono{}, b)
		fs := r.all()
		fs = append(fs, r.f) // the last page again, now with Allow
		at := map[Action]layout.Rect{}
		for _, f := range fs {
			for _, bt := range f.Buttons {
				if old, ok := at[bt.Target.Action]; ok && old != bt.Box {
					t.Errorf("%dx%d: %v moved from %+v to %+v", b.W, b.H, bt.Target.Action, old, bt.Box)
				}
				at[bt.Target.Action] = bt.Box
			}
		}
		if len(at) != 4 {
			t.Fatalf("%dx%d: buttons %v", b.W, b.H, at)
		}
		for a, ra := range at {
			for o, ro := range at {
				if a != o && overlaps(ra, ro) {
					t.Errorf("%dx%d: %v %+v overlaps %v %+v", b.W, b.H, a, ra, o, ro)
				}
			}
		}
	}
}

func TestOldPressNeverFitsAnotherPage(t *testing.T) {
	r := read(t, decisionView("Run", "", strings.Repeat("echo hi\n", 200)), &mono{}, Bounds{W: 400, H: 264})
	next, deny := mustButton(t, r.f, ActionNext), mustButton(t, r.f, ActionDeny)
	r.c.presented(r.f)
	r.turn(ActionNext)
	check := func(where string) {
		t.Helper()
		for _, b := range []Button{next, deny} {
			if got, ok := r.f.Resolve(b.Target, b.Box.X+1, b.Box.Y+1); ok {
				t.Errorf("%s: a press from the first showing resolved to %+v", where, got)
			}
		}
		if r.c.turnPage(next.Target) {
			t.Errorf("%s: the first showing's Next turned a page", where)
		}
	}
	check("page 2")
	r.turn(ActionPrevious)
	if r.f.Page != 1 {
		t.Fatalf("on page %d", r.f.Page)
	}
	check("page 1 again")
}

func TestReadingStartsOverWhenAnythingChanges(t *testing.T) {
	base := decisionView("Run", "Runs a command", strings.Repeat("echo hi\n", 200))
	b := Bounds{W: 400, H: 264}
	changes := map[string]func(r *reading){
		"id":           func(r *reading) { r.v.Approval.ID = "q2" },
		"step":         func(r *reading) { r.v.Approval.StepID = "s2" },
		"title":        func(r *reading) { r.v.Approval.Title = "Run it" },
		"risk":         func(r *reading) { r.v.Approval.Risk = "Deletes files" },
		"detail":       func(r *reading) { r.v.Approval.Detail += "rm" },
		"turn":         func(r *reading) { r.v.Turn++ },
		"conversation": func(r *reading) { r.v.Conversation = "c2" },
		"width":        func(r *reading) { r.b.W = 380 },
		"height":       func(r *reading) { r.b.H = 300 },
		"gone and back": func(r *reading) {
			v := r.v
			r.v.HasApproval, r.v.Approval, r.v.State = false, hudmodel.Approval{}, core.StateThinking
			r.update()
			r.v = v
		},
	}
	for name, change := range changes {
		r := read(t, base, &mono{}, b)
		r.all()
		if !allows(*r.f) {
			t.Fatal("fixture: never allowable")
		}
		old := mustButton(t, r.f, ActionDeny).Target
		change(r)
		r.update()
		if r.f.Page != 1 || allows(*r.f) {
			t.Errorf("%s: page %d, Allow %v", name, r.f.Page, allows(*r.f))
		}
		if mustButton(t, r.f, ActionDeny).Target.Serial == old.Serial {
			t.Errorf("%s: the old serial survived", name)
		}
		if r.c.turnPage(mustButton(t, r.f, ActionNext).Target) {
			t.Errorf("%s: the new first page counts as seen", name)
		}
	}
	// What is not the decision leaves the reader where they are.
	r := read(t, base, &mono{}, b)
	r.c.presented(r.f)
	r.turn(ActionNext)
	r.v.Level, r.v.AssistantMessage, r.v.Yolo = 0.5, "Resposta anterior", true
	r.update()
	if r.f.Page != 2 {
		t.Errorf("an unrelated change moved the reader to page %d", r.f.Page)
	}
	// Once answered, the page stays, without its buttons.
	r.v.Approval.Answered = true
	r.update()
	for _, bt := range r.f.Buttons {
		if bt.Target.ApprovalID != "" {
			t.Errorf("an answered decision offers %v", bt.Target.Action)
		}
	}
	if r.f.Page != 2 {
		t.Errorf("answering moved to page %d", r.f.Page)
	}
}

func TestDangerousTextOnALaterPageIsNeverAllowed(t *testing.T) {
	long := strings.Repeat("echo hi\n", 200)
	for name, bad := range map[string]string{
		"bidi": "\u202e", "zero width": "\u200b", "joiner": "\u200d", "escape": "\x1b[2K", "lone CR": "\r",
		"invalid": "\xff", "replacement": "\ufffd", "paragraph separator": "\u2029",
	} {
		// Visible text between the bad characters keeps joiners from making one endless cluster.
		for part, v := range map[string]hudmodel.View{
			"last page":  decisionView("Run", "", long+bad+"rm"),
			"page break": decisionView("Run", "", strings.Repeat("ab"+bad, 1500)),
		} {
			r := read(t, v, &mono{}, Bounds{W: 400, H: 264})
			if r.f.Complete {
				t.Errorf("%s on the %s: the first page claims the decision is exact", name, part)
			}
			fs := r.all()
			if len(fs) < 2 || allows(*r.f) {
				t.Errorf("%s on the %s: %d pages, Allow %v", name, part, len(fs), allows(*r.f))
			}
			mustButton(t, r.f, ActionDeny)
		}
	}
	// Nothing but joiners is one broken cluster: a few "…" on one page, refused all the same.
	joiners := read(t, decisionView("Run", "", strings.Repeat("\u200d", 3000)), &mono{}, Bounds{W: 400, H: 264})
	if fs := joiners.all(); len(fs) != 1 || joiners.f.Complete || allows(*joiners.f) {
		t.Errorf("one broken cluster: %d pages, complete %v, Allow %v", len(fs), joiners.f.Complete, allows(*joiners.f))
	}
	for _, tx := range monoLines(*joiners.f) {
		if tx.S != ellipsis {
			t.Errorf("a broken cluster drew %q", tx.S)
		}
	}
	if d := mustButton(t, joiners.f, ActionDeny); d.Target.ApprovalID != "q" {
		t.Errorf("one broken cluster: Deny answers %q", d.Target.ApprovalID)
	}
	// A character no line can hold is only found when its page is read.
	r := read(t, decisionView("Run", "", long+"𒐫"), wide{}, Bounds{W: 400, H: 264})
	r.all()
	if r.f.Complete || allows(*r.f) {
		t.Errorf("undrawable on the last page: complete %v, Allow %v", r.f.Complete, allows(*r.f))
	}
}

// Bad text that starts a page is caught as well as any other, and the text around it is intact.
func TestDangerousTextRightAfterAPageBreak(t *testing.T) {
	b := Bounds{W: 400, H: 264}
	clean := strings.Repeat("0123456789", 300)
	r := read(t, decisionView("Run", "", clean), &mono{}, b)
	r.all()
	if !allows(*r.f) {
		t.Fatal("fixture: the clean command is never allowed")
	}
	off := r.c.pages.starts[1].off
	for _, bad := range []string{"\xff", "\x00", "\x1b", "\u202e", "\u2028"} {
		r := read(t, decisionView("Run", "", clean[:off]+bad+clean[off:]), &mono{}, b)
		fs := r.all()
		if fs[0].Complete || allows(*r.f) {
			t.Errorf("%q: complete %v, Allow %v", bad, fs[0].Complete, allows(*r.f))
		}
		if ls := monoLines(*fs[1]); !strings.HasPrefix(ls[0].S, "\ufffd") {
			t.Errorf("%q: page 2 starts with %q", bad, ls[0].S)
		}
		if got := commandText(fs); got != clean[:off]+"\ufffd"+clean[off:] {
			t.Errorf("%q: the text around it changed", bad)
		}
	}
}

// flat measures combining marks as nothing, as a real font does.
type flat struct{ mono }

func (f *flat) Advance(s string, ft Font) int {
	return f.mono.Advance(strings.ReplaceAll(s, "\u0301", ""), ft)
}

// A cluster longer than the reading window cannot be shown as one, so it is never allowed; it
// ends all the same.
func TestClusterLongerThanTheWindow(t *testing.T) {
	bomb := "a" + strings.Repeat("\u0301", 3*lineRunes)
	for _, v := range []hudmodel.View{decisionView("Run", "", "ls "+bomb+"\nrm"), decisionView("Run "+bomb, "", "ls")} {
		for _, m := range []Measurer{&mono{}, &flat{}} {
			r := read(t, v, m, Bounds{W: 400, H: 264})
			r.all()
			if r.f.Complete || allows(*r.f) {
				t.Errorf("%T: complete %v, Allow %v", m, r.f.Complete, allows(*r.f))
			}
		}
	}
}

// Empty lines, the one after a final line break included, keep their place over a page break.
func TestEmptyLinesAcrossPages(t *testing.T) {
	for _, detail := range []string{strings.Repeat("\n", 60), "ls" + strings.Repeat("\n", 60), strings.Repeat("ls\n\n", 30), strings.Repeat("\r\n", 60) + "ls\n"} {
		r := read(t, decisionView("Run", "", detail), &mono{}, Bounds{W: 400, H: 264})
		fs := r.all()
		if got, want := commandText(fs), drawnCommand(detail); len(fs) < 2 || got != want {
			t.Errorf("%d pages read %q, want %q", len(fs), got, want)
		}
	}
}

// A tab that wraps at the end of a page goes on with the spaces it has left on the next.
func TestTabSplitByAPageBreak(t *testing.T) {
	detail := strings.Repeat("\t", 300) + "x"
	r := read(t, decisionView("Run", "", detail), &mono{}, Bounds{W: 400, H: 264})
	fs := r.all()
	split := false
	for _, c := range r.c.pages.starts[1:] {
		split = split || c.pad > 0
	}
	if !split {
		t.Fatal("fixture: no page starts inside a tab")
	}
	if got := commandText(fs); got != strings.Repeat(" ", 300*tabStop)+"x" {
		t.Errorf("%d columns read, want %d", len(got)-1, 300*tabStop)
	}
}

// An Allow or a page turn from a decision read whole is worth nothing once it is hidden,
// expired, answered or paused.
func TestStaleButtonsOfADeadDecision(t *testing.T) {
	for name, kill := range map[string]func(*hudmodel.View){
		"hidden":   func(v *hudmodel.View) { v.Visible = false },
		"expired":  func(v *hudmodel.View) { v.Approval.Expired = true },
		"answered": func(v *hudmodel.View) { v.Approval.Answered = true },
		"paused":   func(v *hudmodel.View) { v.State = core.StatePaused },
	} {
		r := read(t, decisionView("Run", "", strings.Repeat("echo hi\n", 60)), &mono{}, Bounds{W: 400, H: 264})
		r.all()
		allow, prev := mustButton(t, r.f, ActionAllow), mustButton(t, r.f, ActionPrevious)
		kill(&r.v)
		r.update()
		for _, b := range []Button{allow, prev} {
			if got, ok := r.f.Resolve(b.Target, b.Box.X+1, b.Box.Y+1); ok {
				t.Errorf("%s: a stale press resolved to %+v", name, got)
			}
		}
		if r.c.turnPage(prev.Target) || r.c.presented(r.f) {
			t.Errorf("%s: the dead decision still pages", name)
		}
		for _, b := range r.f.Buttons {
			if b.Target.ApprovalID != "" {
				t.Errorf("%s: %v is still offered", name, b.Target.Action)
			}
		}
	}
}

// A page costs what is on it: neither the length of the decision nor the pages before it.
func TestPagesCostTheSameHoweverLongTheDecision(t *testing.T) {
	m := &mono{}
	r := read(t, decisionView("Run", "", strings.Repeat("0123456789abcdef", 1<<16)), m, Bounds{W: 1920, H: 1004})
	for range 20 {
		r.c.presented(r.f)
		m.calls, m.runes = 0, 0
		r.turn(ActionNext)
		if m.runes > 40000 || m.calls > 2000 {
			t.Fatalf("page %d: %d measurements over %d runes", r.f.Page, m.calls, m.runes)
		}
	}
	if n := len(r.c.pages.starts); n != 21 {
		t.Errorf("%d page starts kept for 21 pages", n)
	}
}

func TestUnchangedPageDoesNoWork(t *testing.T) {
	m := &mono{}
	r := read(t, decisionView("Run", "", strings.Repeat("echo hi\n", 200)), m, Bounds{W: 400, H: 264})
	r.c.presented(r.f)
	r.turn(ActionNext)
	calls := m.calls
	allocs := testing.AllocsPerRun(100, func() {
		r.v.Level += 0.01
		if f, changed := r.c.Update(r.v, r.b); changed || f != r.f || r.c.presented(f) {
			t.Fatal("an unchanged page recomposed")
		}
	})
	if allocs != 0 || m.calls != calls {
		t.Errorf("unchanged page: %v allocations, %d measurements", allocs, m.calls-calls)
	}
}

// The soft-wrap bar is a mark of the command box. Prose wraps without one.
func TestWrapMarkIsOnlyInTheCommandBox(t *testing.T) {
	p, _ := newTestPainter(t, 192)
	prepareOK(t, p, decisionView(strings.Repeat("palavra ", 20), strings.Repeat("risco ", 30), strings.Repeat("x", 100)), Bounds{W: 400, H: 900})
	f := p.current()
	c := paintFor(t, p)(Target{})
	muted := opaque(style.HUDMuted)
	prose, command := 0, 0
	for i, tx := range f.Texts {
		if i == 0 || tx.Box.Y <= layout.Border || f.Texts[i-1].Font != tx.Font {
			continue // the header, or a block's first line
		}
		r := p.sc.rect(continuedMark(tx.Box))
		px := pixelAt(c, (r.x0+r.x1)/2, (r.y0+r.y1)/2)
		if tx.Font == FontMono {
			command++
			if !tx.Continued || px != muted {
				t.Errorf("wrapped command line %q: continued %v, mark pixel %v", tx.S, tx.Continued, px)
			}
			continue
		}
		prose++
		if tx.Continued || px != opaque(f.Plate) {
			t.Errorf("wrapped prose line %q: continued %v, pixel beside it %v", tx.S, tx.Continued, px)
		}
	}
	if prose < 2 || command < 1 {
		t.Fatalf("fixture: %d wrapped prose lines, %d command lines", prose, command)
	}
}

// Every page paints with readable text at every scale, on a console and a desktop.
func TestPaintLongDecisionPages(t *testing.T) {
	seen := map[string]bool{}
	for _, dpi := range testDPIs {
		for wname, work := range testWorkAreas {
			for name, v := range longDecisionViews() {
				p, _ := newTestPainter(t, dpi)
				checkPages(t, fmt.Sprintf("%s@%s dpi %d", name, wname, dpi), p, v, p.sc.boundsIn(work), seen, func(page string, c *canvas) {
					emitReview(t, "cells-"+name+"-"+wname+"-"+page, dpi, c)
				})
			}
		}
	}
}

func TestPainterPagesOnlyItsOwnFrame(t *testing.T) {
	p, _ := newTestPainter(t, 96)
	if p.turnPage(Target{Action: ActionNext}) || p.markPresented(nil) {
		t.Error("a painter without a frame paged")
	}
	v := decisionView("Run", "", strings.Repeat("echo hi\n", 200))
	b := Bounds{W: 800, H: 564}
	prepareOK(t, p, v, b)
	f := p.current()
	next := mustButton(t, f, ActionNext).Target
	if copied := *f; p.markPresented(&copied) || p.turnPage(next) {
		t.Error("a copy of the frame counted as presented")
	}
	p.markPresented(f)
	if !p.turnPage(next) {
		t.Fatal("Next refused after its page was on screen")
	}
	if p.turnPage(next) || p.markPresented(f) {
		t.Error("the page that was left still acts before the next prepare")
	}
	if changed, err := p.prepare(v, b); err != nil || !changed || p.current().Page != 2 {
		t.Fatalf("after Next: changed %v, %v, page %d", changed, err, p.current().Page)
	}
}
