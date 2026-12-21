package winhud

import (
	"math"
	"slices"
	"strings"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// block is a run of lines in one font: a one-line row, or a part of a decision.
type block struct {
	font  Font
	color style.RGB
	boxed bool // the raised command box
	lines []line
}

func (b *block) height() int {
	h := len(b.lines) * b.font.Spec().Line
	if b.boxed {
		h += 2 * boxPadY
	}
	return h
}

func (b *block) textWidth(w int) int {
	if b.boxed {
		return w - 2*boxPadX
	}
	return w
}

// mark is the visible "…" that stands for lines left out.
func (b *block) mark(w int, m Measurer) line {
	return line{s: fitEnd(ellipsis, b.font, b.textWidth(w), m)}
}

// place draws the block from y and returns the y below it.
func (b *block) place(f *Frame, x, y, w int) int {
	tx, ty, tw := x, y, w
	if b.boxed {
		f.Fills = append(f.Fills, Fill{Box: layout.Rect{X: x, Y: y, W: w, H: b.height()}, Radius: style.RadiusCapsuleButton, Color: style.HUDEntryFill})
		tx, ty, tw = x+boxPadX, y+boxPadY, w-2*boxPadX
	}
	lh := b.font.Spec().Line
	for i, l := range b.lines {
		if l.s != "" {
			f.Texts = append(f.Texts, Text{S: l.s, Font: b.font, Color: b.color, Box: layout.Rect{X: tx, Y: ty + i*lh, W: tw, H: lh}, Continued: l.cont})
		}
	}
	return y + b.height()
}

// composePanel lays an open panel below the header at top: one-line rows in the GTK HUD's
// order (notice, takeover warning, error, pause reason), the decision, the reply, then the
// action row. The decision is shown whole or visibly cut; one-line rows give way to it on a
// short monitor, the least important first.
func composePanel(f *Frame, s layout.Scene, acts []Button, top, monH int, m Measurer) {
	inner := f.W - 2*padX
	for len(acts) > 0 && buttonsWidth(acts) > inner {
		acts = acts[:len(acts)-1] // the primary goes first: Allow, then Resume
	}
	bottom := padX + layout.Border
	actsH := 0
	if len(acts) > 0 {
		actsH = buttonH + gap
	}
	// Every block is followed by one gap; the last one becomes the bottom inset.
	avail := layout.Height(layout.Panel, math.MaxInt32/4, monH) - top - bottom - actsH + gap
	var dec []block
	complete := true
	if s.HasApproval {
		dec, complete = decision(s.Approval, inner, avail, m)
	}
	if !cut(&dec, avail, inner, m) {
		complete = false
	}
	used := 0
	for i := range dec {
		used += dec[i].height() + gap
	}
	before, after := rows(s, inner, avail-used, m)

	y := top
	for _, bs := range [][]block{before, dec, after} {
		for i := range bs {
			y = bs[i].place(f, padX, y, inner) + gap
		}
	}
	if !complete {
		// A decision not shown whole cannot be allowed from here; Deny and Stop still work.
		f.Complete = false
		acts = slices.DeleteFunc(acts, func(b Button) bool { return b.Target.Action == ActionAllow })
	}
	if len(acts) > 0 {
		x := f.W - padX
		for i := len(acts) - 1; i >= 0; i-- {
			x -= acts[i].Box.W
			placeButton(&acts[i], x, y)
			x -= gap
		}
		f.Buttons = append(f.Buttons, acts...)
		y += buttonH + gap
	}
	if y == top {
		f.H = top + layout.Border // nothing below the header
		return
	}
	f.H = y - gap + bottom
}

// decision is a question's title, risk and exact command, wrapped into at most avail pixels
// (plus one line, so cut can tell and mark it). complete is false when any part was cut or
// had a character replaced, or when nothing visible is left to decide on.
func decision(a layout.Approval, w, avail int, m Measurer) ([]block, bool) {
	var bs []block
	complete, visible := true, false
	// lines is what is left of the budget for font, after the blocks so far.
	lines := func(font Font, extra int) int {
		used := 0
		for i := range bs {
			used += bs[i].height() + gap
		}
		return max(0, (avail-used-extra)/font.Spec().Line) + 1
	}
	check := func(s, hidden string) {
		// A replaced or invisible character means the text on screen is not the text.
		complete = complete && !strings.ContainsAny(s, hidden)
		visible = visible || strings.TrimSpace(s) != ""
	}
	prose := func(text string, font Font, c style.RGB) {
		s, ok := flatten(text, false)
		complete = complete && ok
		if s == "" {
			return
		}
		check(s, "\ufffd")
		ls, ok := wrapLine(s, font, w, lines(font, 0), true, m)
		complete = complete && ok && len(ls) > 0
		if len(ls) > 0 {
			bs = append(bs, block{font: font, color: c, lines: ls})
		}
	}
	waiting, _ := style.Accent(core.StateWaiting)
	prose(a.Title, FontLabel, style.HUDLabel)
	prose(a.Risk, FontMeta, waiting.Text)
	if a.Detail != "" {
		b := block{font: FontMono, color: style.HUDLabel, boxed: true}
		if b.textWidth(w) <= 0 {
			return bs, false
		}
		src, whole := exactLines(a.Detail)
		complete = complete && whole
		budget := lines(FontMono, 2*boxPadY)
		for _, l := range src {
			check(l, "\ufffd\u200d") // a joiner draws nothing between command characters
			ls, ok := wrapLine(l, FontMono, b.textWidth(w), budget-len(b.lines), false, m)
			complete = complete && ok
			b.lines = append(b.lines, ls...)
			if len(b.lines) >= budget {
				complete = false // more than fits; cut marks it
				break
			}
		}
		if !whole {
			b.lines = append(b.lines, b.mark(w, m))
		}
		bs = append(bs, b)
	}
	return bs, complete && visible
}

// cut shortens the decision to avail pixels, replacing the last line that fits with "…", and
// reports whether it was left whole.
func cut(bs *[]block, avail, w int, m Measurer) bool {
	used := 0
	for i := range *bs {
		b := &(*bs)[i]
		if used+b.height()+gap <= avail {
			used += b.height() + gap
			continue
		}
		room := avail - used - gap
		if b.boxed {
			room -= 2 * boxPadY
		}
		switch k := room / b.font.Spec().Line; {
		case k >= 1:
			b.lines = append(b.lines[:k-1:k-1], b.mark(w, m))
			*bs = (*bs)[:i+1]
		case i > 0:
			p := &(*bs)[i-1]
			p.lines[len(p.lines)-1] = p.mark(w, m)
			*bs = (*bs)[:i]
		default:
			// Not even a line fits: the mark still shows a decision is there, past the bound.
			b.lines = []line{b.mark(w, m)}
			*bs = (*bs)[:1]
		}
		return false
	}
	return true
}

// rows are the panel's one-line rows that fit in room, split around the decision. When not
// all fit, the least important go first: the reply, the takeover warning, the notice, the
// error, and last the pause reason.
func rows(s layout.Scene, w, room int, m Measurer) (before, after []block) {
	type row struct {
		text  string
		font  Font
		color style.RGB
		prio  int
		after bool
	}
	takeover := ""
	if s.TakeoverOff {
		takeover = copybook.Text(copybook.HUDTakeoverOff)
	}
	reason := ""
	if s.Paused {
		reason = s.Reason
	}
	all := []row{
		{s.Notice, FontMeta, style.HUDMuted, 2, false},
		{takeover, FontMeta, style.HUDMuted, 1, false},
		{s.Error, FontLabel, style.HUDLabel, 3, false},
		{reason, FontLabel, style.HUDLabel, 4, false},
		{s.Reply, FontBody, style.HUDLabel, 0, true},
	}
	// Rows are kept most important first; once one does not fit, nothing less important shows
	// in its place.
	keep := make([]bool, len(all))
	for prio := len(all) - 1; prio >= 0; prio-- {
		i := slices.IndexFunc(all, func(r row) bool { return r.prio == prio })
		if all[i].text == "" {
			continue
		}
		if room < all[i].font.Spec().Line+gap {
			break
		}
		keep[i] = true
		room -= all[i].font.Spec().Line + gap
	}
	for i, r := range all {
		if !keep[i] {
			continue
		}
		txt := fitEnd(oneLine(r.text, false), r.font, w, m)
		if txt == "" {
			continue
		}
		b := block{font: r.font, color: r.color, lines: []line{{s: txt}}}
		if r.after {
			after = append(after, b)
		} else {
			before = append(before, b)
		}
	}
	return before, after
}

// actionButtons is the bottom row of an open panel: a live decision's Deny and Allow, bound to
// its ID, or a pause's Stop and Resume. A decision that is not live has none.
func actionButtons(s layout.Scene, m Measurer) []Button {
	if s.Shape != layout.Panel {
		return nil
	}
	switch {
	case s.Answerable(s.Approval.ID):
		id := s.Approval.ID
		return []Button{
			*newButton(Target{Action: ActionDeny, ApprovalID: id}, copybook.Text(copybook.HUDDeny), false, m),
			*newButton(Target{Action: ActionAllow, ApprovalID: id}, copybook.Text(copybook.HUDAllow), true, m),
		}
	case s.Paused:
		return []Button{
			*newButton(Target{Action: ActionStop}, copybook.Text(copybook.HUDStop), false, m),
			*newButton(Target{Action: ActionResume}, copybook.Text(copybook.HUDResume), true, m),
		}
	}
	return nil
}

func buttonsWidth(bs []Button) int {
	w := 0
	for i, b := range bs {
		if i > 0 {
			w += gap
		}
		w += b.Box.W
	}
	return w
}
