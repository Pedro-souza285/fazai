package winhud

import (
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/copybook"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// A decision is shown whole, however long: its title, risk and exact command are one stream of
// lines, cut into pages the height of the work area. Only the page on screen is laid out; the
// pager remembers where each visited page starts, never its text. Allow is offered once every
// page was on screen.

const (
	// lineRunes is how much of a source line is read to fit one drawn line. A longer drawn
	// line (hundreds of zero-width characters) breaks here.
	lineRunes = 512
	// unknownPanelH stands in for the work area's height when it is not known, so a page is
	// always bounded.
	unknownPanelH = 20 * style.CapsuleRowH
)

// segment is a part of the decision's stream.
type segment uint8

const (
	segTitle segment = iota
	segRisk
	segDetail
	segDone
)

func (s segment) font() Font {
	switch s {
	case segTitle:
		return FontLabel
	case segRisk:
		return FontMeta
	}
	return FontMono
}

func (s segment) block() block {
	b := block{font: s.font(), color: style.HUDLabel, boxed: s == segDetail}
	if s == segRisk {
		waiting, _ := style.Accent(core.StateWaiting)
		b.color = waiting.Text
	}
	return b
}

// blockRoom is the height a block of s takes with one line, its gap included.
func (s segment) blockRoom() int {
	h := s.font().Spec().Line + gap
	if s == segDetail {
		h += 2 * boxPadY
	}
	return h
}

// textCursor is where a drawn line starts: a byte offset in a segment, the column reached in
// the source line (for tabs), the spaces left of a tab that wrapped, and whether the line
// continues the one before it.
type textCursor struct {
	seg  segment
	off  int
	col  int
	pad  int
	cont bool
}

// question is everything that makes a decision the same decision. Any change starts over.
type question struct {
	conv                          string
	turn                          int
	id, step, title, risk, detail string
}

func (q *question) text(s segment) string {
	switch s {
	case segTitle:
		return q.title
	case segRisk:
		return q.risk
	case segDetail:
		return q.detail
	}
	return ""
}

// serials numbers what buttons are bound to, across every pager of the process, so a press
// kept from an earlier page, question or painter never equals a later target.
var serials atomic.Uint64

// pager is the reading state of the decision on screen.
type pager struct {
	live bool
	q    question
	// safe: every character is drawn as itself. visible: there is something to decide on.
	safe, visible bool

	w, one, many int // text width, and the room on an only page and on one of several
	room         int // the room in use, one of the two
	kept         int // the room set aside for a notice, already taken from the others

	starts     []textCursor // where each visited page starts
	next       textCursor   // where the page after the current one starts
	at         int          // the current page
	shown      int          // the pages before this were on screen, in order
	paged      bool         // the decision takes more than one page
	end        bool         // the last of starts is the final page
	broken     bool         // a part cannot be shown at all in this room
	undrawable bool         // a character wider than its line was drawn as "…"

	serial uint64
	win    runeWindow
}

// bind follows the view: a new question, turn or conversation, or no question, starts over.
// The text is checked once per question, without allocating.
func (p *pager) bind(v hudmodel.View, on bool) {
	if !on {
		if p.live {
			*p = pager{win: p.win}
		}
		return
	}
	a := &v.Approval
	q := question{conv: v.Conversation, turn: v.Turn, id: a.ID, step: a.StepID, title: a.Title, risk: a.Risk, detail: a.Detail}
	if p.live && p.q == q {
		return
	}
	*p = pager{win: p.win, live: true, q: q}
	p.safe, p.visible = inspect(&q)
}

// page lays out the current page for text width w, with room one for an only page and many for
// one of several (negative when paging is impossible). Another width or room moves every page
// break, so it starts over from the first page with nothing seen.
func (p *pager) page(w, one, many int, m Measurer) []block {
	if p.kept > 0 && !p.holds(many-p.kept) {
		p.kept = 0 // the work area shrank: the decision needs the room
	}
	one, many = one-p.kept, many-p.kept
	if len(p.starts) > 0 && p.w == w && p.one == one && p.many == many {
		return p.marked(p.layAt(m), m)
	}
	p.w, p.one, p.many, p.room = w, one, many, one
	p.starts = append(p.starts[:0], p.settle(textCursor{}))
	p.at, p.shown = 0, 0
	p.paged, p.end, p.broken, p.undrawable = false, false, false, false
	p.serial = serials.Add(1)
	bs := p.layAt(m)
	if p.end || p.broken {
		return p.marked(bs, m)
	}
	if !p.holds(many) {
		p.broken = true
		return p.marked(bs, m)
	}
	p.paged = true
	if many != one {
		p.room = many
		bs = p.layAt(m)
	}
	return bs
}

// holds reports whether a page of the given room has a line's place for every part.
func (p *pager) holds(room int) bool {
	for s := segTitle; s < segDone; s++ {
		if p.settle(textCursor{seg: s}).seg == s && s.blockRoom() > room {
			return false
		}
	}
	return true
}

// reserve sets h aside for a notice that is there before the question's first layout, when
// pages of room many can spare it. A decision that fits one page beside the notice is laid out
// as it would be without. The room stays set aside for as long as the question is up: the
// notice going away must not start the reader over.
func (p *pager) reserve(h, many int) {
	if len(p.starts) == 0 && p.holds(many-h) {
		p.kept = h
	}
}

// keep is reserve for a notice that comes later: only when bs, the page just laid out, leaves
// it no room. It reports whether the page must be laid out again.
func (p *pager) keep(h int, bs []block) bool {
	if p.kept > 0 || p.broken || !p.paged && p.room-blocksHeight(bs) >= h || !p.holds(p.many-h) {
		return false
	}
	p.kept = h
	return true
}

// blocksHeight is what bs take with the gap after each.
func blocksHeight(bs []block) int {
	h := 0
	for i := range bs {
		h += bs[i].height() + gap
	}
	return h
}

// marked ends a decision that cannot be read whole with "…", even past the room when not one
// line fits.
func (p *pager) marked(bs []block, m Measurer) []block {
	if !p.broken {
		return bs
	}
	if len(bs) == 0 {
		b := segTitle.block()
		b.lines = []line{b.mark(p.w, m)}
		return []block{b}
	}
	b := &bs[len(bs)-1]
	b.lines[len(b.lines)-1] = b.mark(p.w, m)
	return bs
}

// layAt fills the room with lines from the current page's start and notes where the next page
// starts, or that there is none.
func (p *pager) layAt(m Measurer) []block {
	var bs []block
	c := p.starts[p.at]
	used, seg := 0, segDone
	for c.seg != segDone {
		need := c.seg.font().Spec().Line
		if c.seg != seg {
			need = c.seg.blockRoom()
		}
		if used+need > p.room {
			break
		}
		if c.seg != seg {
			b := c.seg.block()
			if b.textWidth(p.w) <= 0 {
				p.broken = true
				break
			}
			bs, seg = append(bs, b), c.seg
		}
		b := &bs[len(bs)-1]
		l, next, ok := p.line(c, b.textWidth(p.w), m)
		if !ok {
			p.undrawable = true
		}
		b.lines = append(b.lines, l)
		used += need
		c = next
	}
	p.next = c
	if c.seg == segDone && p.at == len(p.starts)-1 {
		p.end = true
	}
	return bs
}

// line fits one drawn line of w pixels at c with fitPrefix, and gives where the next starts.
// Prose drops the spaces at a break; the command keeps every character.
func (p *pager) line(c textCursor, w int, m Measurer) (l line, next textCursor, ok bool) {
	prose := c.seg != segDetail
	stop := p.win.fill(p.q.text(c.seg), c, prose)
	piece, n, ok := fitPrefix(p.win.rs, c.seg.font(), w, prose, stop == stopFull, m)
	switch {
	case n < len(p.win.rs) || stop == stopFull:
		at := p.win.at[n-1]
		next = textCursor{seg: c.seg, off: at.off, pad: at.pad, col: c.col + n, cont: true}
	case stop == stopLine:
		next = textCursor{seg: c.seg, off: p.win.after}
	default:
		next = textCursor{seg: c.seg + 1}
	}
	return line{s: piece, cont: c.cont}, p.settle(next), ok
}

// settle moves c past what draws nothing: spaces where a prose line starts, and empty parts.
func (p *pager) settle(c textCursor) textCursor {
	for c.seg < segDetail {
		s := p.q.text(c.seg)
		if c.off = skipSpace(s, c.off); c.off < len(s) {
			return c
		}
		c = textCursor{seg: c.seg + 1}
	}
	if c.seg == segDetail && p.q.detail == "" {
		return textCursor{seg: segDone}
	}
	return c
}

// allowable reports that nothing read so far keeps the decision from being allowed.
func (p *pager) allowable() bool {
	return p.live && p.safe && p.visible && !p.broken && !p.undrawable
}

// read reports that every page was on screen.
func (p *pager) read() bool { return p.end && p.shown == len(p.starts) }

func (p *pager) hasNext() bool { return p.at < len(p.starts)-1 || !p.end }

// turn moves one page. The next page opens only once the current one was on screen.
func (p *pager) turn(a Action) bool {
	switch {
	case !p.paged:
		return false
	case a == ActionPrevious && p.at > 0:
		p.at--
	case a == ActionNext && p.hasNext() && p.shown > p.at:
		if p.at == len(p.starts)-1 {
			p.starts = append(p.starts, p.next)
		}
		p.at++
	default:
		return false
	}
	p.serial = serials.Add(1)
	return true
}

// present records that the current page was on screen.
func (p *pager) present() { p.shown = max(p.shown, p.at+1) }

// windowStop is why a runeWindow ends.
type windowStop uint8

const (
	stopText windowStop = iota // the text ended
	stopLine                   // the source line ended
	stopFull                   // the window is full and more follows
)

// textPos is the source position after a drawn character: a tab is several spaces at one
// offset, pad of them still to draw.
type textPos struct{ off, pad int }

// runeWindow is the start of one source line as it is drawn, reused line after line.
type runeWindow struct {
	rs    []rune
	at    []textPos
	after int // the offset after the line break, for stopLine
}

func (w *runeWindow) add(r rune, off, pad int) {
	w.rs = append(w.rs, r)
	w.at = append(w.at, textPos{off, pad})
}

// fill reads what is drawn from c. Prose has one space for every run of whitespace, line
// breaks included, and none at its end. The command keeps every space, with tabs expanded to
// the next tab stop and CRLF or LF ending the line. Unsafe characters read as U+FFFD.
func (w *runeWindow) fill(s string, c textCursor, prose bool) windowStop {
	w.rs, w.at = w.rs[:0], w.at[:0]
	i := c.off
	for n := c.pad - 1; n >= 0; n-- {
		w.add(' ', i, n)
	}
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if prose && isSpace(r) {
			end := skipSpace(s, i)
			if end == len(s) {
				return stopText
			}
			if len(w.rs) >= lineRunes {
				return stopFull
			}
			w.add(' ', end, 0)
			i = end
			continue
		}
		if !prose {
			if r == '\n' {
				w.after = i + 1
				return stopLine
			}
			if crlf(s, i) {
				i++
				continue
			}
		}
		if len(w.rs) >= lineRunes {
			return stopFull
		}
		i += size
		switch {
		case !prose && r == '\t':
			for n := tabStop - (c.col+len(w.rs))%tabStop - 1; n >= 0; n-- {
				w.add(' ', i, n)
			}
		case unsafeRune(r, size) || lineSeparator(r):
			w.add(utf8.RuneError, i, 0)
		default:
			w.add(r, i, 0)
		}
	}
	return stopText
}

// inspect reads a question once. safe is false when a character is not drawn as itself: a
// control, invisible, bidi or invalid one, a replacement character that is already in the
// text, or a joiner in the command, which draws nothing between command characters. visible is
// false when there is nothing on screen to decide on.
func inspect(q *question) (safe, visible bool) {
	safe = true
	for seg := segTitle; seg < segDone; seg++ {
		s, prose := q.text(seg), seg != segDetail
		for i := 0; i < len(s); {
			r, size := utf8.DecodeRuneInString(s[i:])
			switch {
			case prose && isSpace(r), !prose && (r == '\n' || r == '\t' || crlf(s, i)):
			case r == utf8.RuneError, unsafeRune(r, size), !prose && (r == '\u200d' || lineSeparator(r)):
				safe, visible = false, true
			case !isSpace(r) && r != '\u200d' && !unicode.In(r, unicode.Mn, unicode.Me):
				visible = true // a joiner or a combining mark alone draws nothing to decide on
			}
			i += size
		}
	}
	return safe, visible
}

// lineSeparator reports the Unicode line and paragraph separators, which GDI does not break at.
func lineSeparator(r rune) bool { return r == '\u2028' || r == '\u2029' }

func isSpace(r rune) bool { return unicode.IsSpace(r) || lineSeparator(r) }

func crlf(s string, i int) bool { return strings.HasPrefix(s[i:], "\r\n") }

// skipSpace is the offset of the first character from i on that is not whitespace.
func skipSpace(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !isSpace(r) {
			break
		}
		i += size
	}
	return i
}

// pageControls are the four button slots under a paged decision. A slot whose button is not
// offered stays empty and the capsule's height does not change from page to page, so no button
// ever takes another's place: Allow never appears where Next was just clicked.
type pageControls struct {
	prev, next, deny, allow Button
	rows                    int // 0 when not even one button a row fits
}

func newPageControls(id string, inner int, m Measurer) pageControls {
	mk := func(a Action, k copybook.Key, primary bool) Button {
		return *newButton(Target{Action: a, ApprovalID: id}, copybook.Text(k), primary, m)
	}
	c := pageControls{
		prev: mk(ActionPrevious, copybook.HUDPrevious, false), next: mk(ActionNext, copybook.HUDNext, false),
		deny: mk(ActionDeny, copybook.HUDDeny, false), allow: mk(ActionAllow, copybook.HUDAllow, true),
	}
	turn, answer := c.prev.Box.W+gap+c.next.Box.W, c.deny.Box.W+gap+c.allow.Box.W
	switch {
	case turn+gap+answer <= inner:
		c.rows = 1
	case max(turn, answer) <= inner:
		c.rows = 2
	case max(c.prev.Box.W, c.next.Box.W, c.deny.Box.W, c.allow.Box.W) <= inner:
		c.rows = 4
	}
	return c
}

// controlsH is the height of n rows of buttons with the gap above each but the first.
func controlsH(n int) int { return n*(buttonH+gap) - gap }

// place puts every slot in its row between x and right: Previous and Next from the left, Deny
// and Allow from the right, each on its own row when the capsule is very narrow.
func (c *pageControls) place(x, right, y int) {
	step := buttonH + gap
	if c.rows == 4 {
		for i, b := range []*Button{&c.prev, &c.next, &c.deny, &c.allow} {
			placeButton(b, x, y+i*step)
		}
		return
	}
	placeButton(&c.prev, x, y)
	placeButton(&c.next, x+c.prev.Box.W+gap, y)
	y += (c.rows - 1) * step
	placeButton(&c.allow, right-c.allow.Box.W, y)
	placeButton(&c.deny, c.allow.Box.X-gap-c.deny.Box.W, y)
}

// composePage lays out one page of a decision. The capsule takes the whole height limit; acts
// are the buttons of a decision that is not live.
func composePage(f *Frame, s layout.Scene, pg *pager, dec []block, ctl pageControls, acts []Button, top, limit int, m Measurer) {
	inner, right := f.W-2*padX, f.W-padX
	f.H, f.Page = limit, pg.at+1
	before, after := rows(s, inner, pg.room+pg.kept-blocksHeight(dec), m)
	y := top
	for _, bs := range [][]block{before, dec, after} {
		for i := range bs {
			y = bs[i].place(f, padX, y, inner) + gap
		}
	}
	bottom := limit - padX - layout.Border
	if !s.Answerable(s.Approval.ID) {
		placeRight(acts, right, bottom-buttonH)
		f.Buttons = append(f.Buttons, acts...)
		return
	}
	first := bottom - controlsH(ctl.rows)
	ctl.place(padX, right, first)
	offer := func(b Button, on bool) {
		if on {
			b.Target.Serial = pg.serial
			f.Buttons = append(f.Buttons, b)
		}
	}
	offer(ctl.prev, pg.at > 0)
	offer(ctl.next, pg.hasNext())
	offer(ctl.deny, true)
	offer(ctl.allow, pg.allowable() && pg.read())
	// The page number sits in the room beside Next, where there is any.
	label := copybook.PageN(f.Page)
	x := ctl.next.Box.X + ctl.next.Box.W + gap
	if ctl.rows == 1 {
		right = ctl.deny.Box.X - gap
	}
	if w := m.Advance(label, FontMeta); ctl.rows != 4 && w <= right-x {
		f.Texts = append(f.Texts, Text{S: label, Font: FontMeta, Color: style.HUDMuted, Box: layout.Rect{X: x, Y: first, W: w, H: buttonH}})
	}
}
