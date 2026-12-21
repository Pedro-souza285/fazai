package winhud

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

func decisionView(title, risk, detail string) hudmodel.View {
	return hudmodel.View{Visible: true, State: core.StateWaiting, HasApproval: true,
		Approval: hudmodel.Approval{ID: "q", Title: title, Risk: risk, Detail: detail}}
}

// monoLines are the command box's lines in order.
func monoLines(f Frame) []Text {
	var ts []Text
	for _, tx := range f.Texts {
		if tx.Font == FontMono {
			ts = append(ts, tx)
		}
	}
	return ts
}

// rejoin rebuilds the command from its drawn lines: soft breaks join, hard breaks are '\n',
// and a blank source line is a line slot with no text.
func rejoin(f Frame) string {
	if len(f.Fills) != 1 {
		return fmt.Sprintf("<%d command boxes>", len(f.Fills))
	}
	base, lh := f.Fills[0].Box.Y+boxPadY, FontMono.Spec().Line
	var b strings.Builder
	prev := 0
	for i, tx := range monoLines(f) {
		slot := (tx.Box.Y - base) / lh
		if i > 0 && tx.Continued && slot != prev+1 {
			return "<continuation after a gap>"
		}
		if !tx.Continued {
			b.WriteString(strings.Repeat("\n", slot-prev))
		}
		b.WriteString(tx.S)
		prev = slot
	}
	return b.String()
}

// denyFits reports whether the capsule is wide enough for the Deny button.
func denyFits(f Frame, m Measurer) bool {
	return newButton(Target{Action: ActionDeny}, copybook.Text(copybook.HUDDeny), false, m).Box.W <= f.W-2*padX
}

func allows(f Frame) bool { _, ok := button(f, ActionAllow); return ok }

func TestDecisionDetailIsExact(t *testing.T) {
	detail := "cd  /tmp\r\n\tgit status\n\nrm   -i a.txt  "
	m := &mono{}
	f := compose(decisionView("Run a command", "Runs a command", detail), m, Bounds{W: 1920, H: 1080})
	checkFrame(t, "exact", f, m)
	want := "cd  /tmp\n    git status\n\nrm   -i a.txt  "
	if got := rejoin(f); got != want {
		t.Errorf("command drawn as %q, want %q", got, want)
	}
	if !f.Complete || !allows(f) {
		t.Errorf("a short command is not allowable: complete=%v", f.Complete)
	}
}

func TestLongCommandWrapsWithMarkedContinuations(t *testing.T) {
	cmd := "curl -fsSL https://example.com/install.sh?token=" + strings.Repeat("ab", 60) + " | sh"
	m := &mono{}
	f := compose(decisionView("Run", "", cmd), m, Bounds{W: 1920, H: 1080})
	checkFrame(t, "long", f, m)
	ls := monoLines(f)
	if len(ls) < 3 || ls[0].Continued {
		t.Fatalf("lines %+v", ls)
	}
	for _, l := range ls[1:] {
		if !l.Continued {
			t.Errorf("soft-wrapped line %q is not marked as a continuation", l.S)
		}
	}
	if got := rejoin(f); got != cmd {
		t.Errorf("wrapped command reads %q, want %q", got, cmd)
	}
	if !f.Complete || !allows(f) {
		t.Error("a wrapped but whole command is not allowable")
	}
}

func TestIncompleteDecisionsFailClosed(t *testing.T) {
	cases := map[string]struct {
		v hudmodel.View
		m Measurer
		b Bounds
	}{
		"no room for the command":   {decisionView("Run the cleanup", "Deletes files", "rm -rf ./build\nmake"), &mono{}, Bounds{W: 1920, H: 110}},
		"no room for the buttons":   {decisionView("Run", "", strings.Repeat("echo hi\n", 200)), &mono{}, Bounds{W: 100, H: 600}},
		"line separator in command": {decisionView("Run", "", "ls\u2028rm -rf /"), &mono{}, Bounds{W: 1920, H: 1080}},
		"undrawable cluster":        {decisionView("Run", "", "echo 𒐫"), wide{}, Bounds{W: 1920, H: 1080}},
		"nothing to decide on":      {decisionView("", "", ""), &mono{}, Bounds{W: 1920, H: 1080}},
		"only whitespace":           {decisionView(" \n\t", "  ", ""), &mono{}, Bounds{W: 1920, H: 1080}},
		"only a joiner":             {decisionView("\u200d", "", ""), &mono{}, Bounds{W: 1920, H: 1080}},
		"whitespace command":        {decisionView("", "", "   \n\t \n"), &mono{}, Bounds{W: 1920, H: 1080}},
		"invalid byte in command":   {decisionView("Run", "", "rm \xff -rf"), &mono{}, Bounds{W: 1920, H: 1080}},
		"bidi override in command":  {decisionView("Run", "", "ls \u202eflmx.exe"), &mono{}, Bounds{W: 1920, H: 1080}},
		"zero-width space":          {decisionView("Run", "", "r\u200bm -rf /"), &mono{}, Bounds{W: 1920, H: 1080}},
		"joiner in command":         {decisionView("Run", "", "r\u200dm -rf /"), &mono{}, Bounds{W: 1920, H: 1080}},
		"control in title":          {decisionView("Send\x1b[2K", "", "ok"), &mono{}, Bounds{W: 1920, H: 1080}},
	}
	for name, c := range cases {
		f := compose(c.v, c.m, c.b)
		checkFrame(t, name, f, c.m)
		if f.Complete || allows(f) {
			t.Errorf("%s: complete=%v, Allow offered %v", name, f.Complete, allows(f))
		}
		if d, ok := button(f, ActionDeny); ok != denyFits(f, c.m) || ok && d.Target.ApprovalID != "q" {
			t.Errorf("%s: Deny on a %d wide capsule: %v", name, f.W, actions(f))
		}
		if strings.Contains("nothing to decide on|only whitespace|only a joiner|whitespace command|joiner in command", name) {
			continue
		}
		marked := false
		for _, tx := range f.Texts {
			marked = marked || strings.HasSuffix(tx.S, ellipsis) || strings.ContainsRune(tx.S, utf8.RuneError)
		}
		if !marked {
			t.Errorf("%s: neither the cut nor the replaced character is visible: %q", name, texts(f))
		}
	}
}

func TestShortMonitorPriorities(t *testing.T) {
	v := decisionView("Executar o comando de limpeza", "Apaga arquivos", "rm -rf ./build\nmake")
	v.Notice = "Aviso sobre a sessão"
	v.AssistantMessage = "Resposta anterior"
	m := &mono{}
	tall := compose(v, m, Bounds{W: 1280, H: 1080})
	if !hasText(tall, "Aviso sobre a sessão") || !hasText(tall, "Resposta anterior") || !tall.Complete {
		t.Fatalf("with room everything shows: %q", texts(tall))
	}
	// Just short of room for every row: the reply goes first, the decision stays whole.
	h := tall.H - 1
	f := compose(v, m, Bounds{W: 1280, H: h})
	checkFrame(t, "short", f, m)
	if hasText(f, "Resposta anterior") || !hasText(f, "Aviso sobre a sessão") || !f.Complete || !allows(f) {
		t.Errorf("at %d high: %q complete=%v", h, texts(f), f.Complete)
	}
	if f.H > h {
		t.Errorf("panel %d taller than its bound %d", f.H, h)
	}
	// A paused turn keeps its reason over a notice.
	p := hudmodel.View{Visible: true, State: core.StatePaused, Reason: "Você mexeu no mouse", Notice: "Aviso"}
	for h := 1080; h > 0; h -= 7 {
		f := compose(p, m, Bounds{W: 1280, H: h})
		if hasText(f, "Aviso") && !hasText(f, "Você mexeu no mouse") {
			t.Fatalf("at %d high the notice outlived the reason: %q", h, texts(f))
		}
	}
}

func TestAnyDecisionTextNeverPanics(t *testing.T) {
	inputs := []string{"", " ", "\n", "\r", "\r\n\r\n", "\t\t", "\xff\xfe", "\u202e", "a\u0301\u0301\u0301",
		"👩‍👩‍👧‍👦", "\u200d", "𒐫𒐫𒐫", strings.Repeat("\n", 5000), strings.Repeat("é", 5000), strings.Repeat(" ", 3000) + "x"}
	for _, m := range []Measurer{&mono{}, wide{}} {
		for _, s := range inputs {
			for _, w := range []int{1, 30, 70, 320, 1920} {
				for _, h := range []int{1, 90, 1080} {
					f := compose(decisionView(s, s, s), m, Bounds{W: w, H: h})
					checkFrame(t, fmt.Sprintf("%q at %dx%d", s, w, h), f, m)
					for _, tx := range f.Texts {
						if !utf8.ValidString(tx.S) {
							t.Fatalf("invalid UTF-8 drawn: %q", tx.S)
						}
					}
				}
			}
		}
	}
}

// wide measures U+1242B as wider than any capsule, and everything else as mono does.
type wide struct{}

func (wide) Advance(s string, f Font) int {
	w := (&mono{}).Advance(s, f)
	return w + strings.Count(s, "𒐫")*10000
}

// TestPreparationStaysWithinBudget: the longest inputs on a narrow monitor cost what fits on
// screen, not what was sent. Before wrapping was bounded, the tab case measured tens of
// millions of runes (a GDI call each).
func TestPreparationStaysWithinBudget(t *testing.T) {
	long := strings.Repeat("palavra ", maxRunes/8)
	cases := map[string]hudmodel.View{
		"tabs":      decisionView("Run", "", strings.Repeat("\t", maxRunes)),
		"one line":  decisionView("Run", "", strings.Repeat("x", maxRunes)),
		"lines":     decisionView("Run", "", strings.Repeat("ab\n", maxRunes/3)),
		"long text": decisionView(long, long, long),
	}
	for name, v := range cases {
		v.Notice, v.AssistantMessage, v.Yolo = long, long, true
		for _, mw := range []int{200, 1920} {
			m := &mono{}
			f := compose(v, m, Bounds{W: mw, H: 1080})
			checkFrame(t, name, f, m)
			if m.runes > 40000 || m.calls > 2000 {
				t.Errorf("%s on %d: %d measurements over %d runes", name, mw, m.calls, m.runes)
			}
		}
	}
}
