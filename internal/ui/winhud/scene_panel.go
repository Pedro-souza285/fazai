package winhud

import (
	"math"
	"slices"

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
			f.Texts = append(f.Texts, Text{S: l.s, Font: b.font, Color: b.color, Box: layout.Rect{X: tx, Y: ty + i*lh, W: tw, H: lh}, Continued: b.boxed && l.cont})
		}
	}
	return y + b.height()
}

// composePanel lays an open panel below the header at top: one-line rows in the GTK HUD's
// order (notice, takeover warning, error, pause reason), the decision, the reply, then the
// action row. A decision may take the whole height monH and goes on over further pages when it
// is longer; one-line rows give way to it, the least important first.
func composePanel(f *Frame, s layout.Scene, acts []Button, top, monH int, m Measurer, pg *pager) {
	inner := f.W - 2*padX
	for len(acts) > 0 && buttonsWidth(acts) > inner {
		acts = acts[:len(acts)-1] // the primary goes first: Allow, then Resume
	}
	bottom := padX + layout.Border
	actsH := 0
	if len(acts) > 0 {
		actsH = buttonH + gap
	}
	var dec []block
	var avail int
	if s.HasApproval {
		limit := monH
		if limit <= 0 {
			limit = unknownPanelH
		}
		// Every block is followed by one gap; the last one becomes the bottom inset. The action
		// row keeps its room when the decision is no longer live, so its pages do not move.
		room := func(n int) int { return limit - top - bottom - controlsH(n) }
		ctl := newPageControls(s.Approval.ID, inner, m)
		many := -1
		if ctl.rows > 0 {
			many = room(ctl.rows)
		}
		// A notice can be the answer to something the user just did, such as a refused Yolo
		// toggle, so a decision that fills the work area makes room for it.
		noticeH := FontMeta.Spec().Line + gap
		if s.Notice != "" {
			pg.reserve(noticeH, many)
		}
		dec = pg.page(inner, room(1), many, m)
		if s.Notice != "" && pg.keep(noticeH, dec) {
			dec = pg.page(inner, room(1), many, m)
		}
		if f.Complete = pg.allowable(); !f.Complete {
			// A decision not drawn exactly cannot be allowed from here; Deny and Stop still work.
			acts = slices.DeleteFunc(acts, func(b Button) bool { return b.Target.Action == ActionAllow })
		}
		if pg.paged {
			composePage(f, s, pg, dec, ctl, acts, top, limit, m)
			return
		}
		for i := range acts {
			if isAnswer(acts[i].Target.Action) {
				acts[i].Target.Serial = pg.serial
			}
		}
		avail = pg.room + pg.kept
	} else {
		avail = layout.Height(layout.Panel, math.MaxInt32/4, monH) - top - bottom - actsH + gap
	}
	before, after := rows(s, inner, avail-blocksHeight(dec), m)

	y := top
	for _, bs := range [][]block{before, dec, after} {
		for i := range bs {
			y = bs[i].place(f, padX, y, inner) + gap
		}
	}
	if len(acts) > 0 {
		placeRight(acts, f.W-padX, y)
		f.Buttons = append(f.Buttons, acts...)
		y += buttonH + gap
	}
	if y == top {
		f.H = top + layout.Border // nothing below the header
		return
	}
	f.H = y - gap + bottom
}

// placeRight puts bs in a row at y that ends at right.
func placeRight(bs []Button, right, y int) {
	for i := len(bs) - 1; i >= 0; i-- {
		right -= bs[i].Box.W
		placeButton(&bs[i], right, y)
		right -= gap
	}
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
