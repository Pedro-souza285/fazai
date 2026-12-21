package winhud

import "github.com/nathabonfim59/fazai/internal/core"

// pointer records one button window's mouse input; it runs inside the window procedure, so
// it only updates hover, press and click state, with no presenting and no controller call.
// settle shows the hover and acts on a completed click.
//
// Input counts only while the overlay allows it, and only if it was stamped after the last
// guard edge and after the window was bound to its current button: a message queued before a
// guard, or before the window was reused for another button, is dropped. A click is a press
// and a release on the same live button within one input generation.
func (l *hudLoop) pointer(tg *target, k pointerKind, x, y int, at uint32) {
	if k == pointerWheel {
		l.pageInput(k, x, y, at)
		return
	}
	if l.closed || l.inside {
		return
	}
	l.inside = true
	defer func() { l.inside = false }()
	l.checkGuard()
	if k == pointerLeave {
		if l.wantHover == tg {
			l.wantHover = nil
		}
		if l.press.tg == tg {
			l.press = pressState{}
		}
		return
	}
	if when := stampTime(l.plat.inputClock(), at); when <= l.inputSince || when <= tg.since {
		if l.press.tg == tg {
			l.press = pressState{}
		}
		return
	}
	switch k {
	case pointerMove:
		if _, ok := l.hit(tg, x, y); ok && l.ov.inputAllowed() {
			l.wantHover = tg
		} else if l.wantHover == tg {
			l.wantHover = nil
		}
	case pointerDown:
		l.down(tg, x, y)
	case pointerUp:
		l.up(tg, x, y)
	}
}

// stampTime is when input stamped at happened on the 64-bit input clock, which reads now. A
// stamp is the clock's low 32 bits, and a queued message is always younger than the 49.7 days
// they span, so its age is the stamp's distance back from now modulo 2^32. A stamp ahead of now
// (never sent by Windows) reads as almost 50 days old: dropped.
func stampTime(now uint64, at uint32) uint64 {
	age := uint64(uint32(now) - at)
	if age > now {
		return 0
	}
	return now - age
}

// checkGuard voids hover, any press and any pending click when a guard started, ended or holds
// since they began, and stamps the edge so input queued before it is dropped.
func (l *hudLoop) checkGuard() {
	gen, allowed := l.ov.inputGeneration(), l.ov.inputAllowed()
	if gen == l.gen && allowed {
		return
	}
	if gen != l.gen {
		l.gen, l.inputSince = gen, l.plat.inputClock()
	}
	l.press, l.click = pressState{}, pressState{}
	l.pages.drop()
	l.wantHover = nil
}

// capsulePoint is device pixel (x, y) of tg's window in logical capsule pixels; ok is false
// outside the window.
func (l *hudLoop) capsulePoint(tg *target, x, y int) (lx, ly int, ok bool) {
	if !tg.inUse || x < 0 || y < 0 || x >= tg.at.w() || y >= tg.at.h() {
		return 0, 0, false
	}
	return l.sc.logical(tg.at.x0 + x), l.sc.logical(tg.at.y0 + y), true
}

// hit is the live button under device pixel (x, y) of tg's window: the frame on screen must
// place tg's own button there, and an answer must be to the question that frame shows.
func (l *hudLoop) hit(tg *target, x, y int) (Target, bool) {
	lx, ly, ok := l.capsulePoint(tg, x, y)
	if !ok || l.frame == nil {
		return Target{}, false
	}
	t, ok := l.frame.Hit(lx, ly)
	if !ok || t != tg.t {
		return Target{}, false
	}
	return t, true
}

func (l *hudLoop) down(tg *target, x, y int) {
	l.press = pressState{}
	if !l.ov.inputAllowed() {
		return
	}
	t, ok := l.hit(tg, x, y)
	if !ok {
		return
	}
	v := l.model.View()
	l.press = pressState{t: t, tg: tg, gen: l.ov.inputGeneration(), conv: v.Conversation, turn: v.Turn, ok: true}
}

// up completes a click when the release resolves the pressed target on the frame on screen
// (Frame.Resolve), in the same window and input generation. The click waits for settle.
func (l *hudLoop) up(tg *target, x, y int) {
	p := l.press
	l.press = pressState{}
	if !p.ok || p.tg != tg || !l.ov.inputAllowed() || l.ov.inputGeneration() != p.gen || l.frame == nil {
		return
	}
	lx, ly, ok := l.capsulePoint(tg, x, y)
	if !ok {
		return
	}
	if _, ok := l.frame.Resolve(p.t, lx, ly); !ok {
		return
	}
	l.click = p
}

// runClick acts on a completed click, outside any window procedure. Everything is checked
// again: input still allowed in the click's generation, the window still bound to the button,
// the button still live on the frame on screen, the same conversation and turn on screen as at
// the press, and the controller's own state, which may be ahead of the events applied so far:
// an answer needs it waiting on that very question, Stop a busy turn of that conversation,
// Resume a paused one. A Stop pressed in an earlier turn never stops a later one.
func (l *hudLoop) runClick() {
	c := l.click
	l.click = pressState{}
	if !c.ok || !l.ov.inputAllowed() || l.ov.inputGeneration() != c.gen || !c.tg.inUse || c.tg.t != c.t || l.frame == nil {
		return
	}
	if v := l.model.View(); v.Conversation != c.conv || v.Turn != c.turn {
		return
	}
	switch c.t.Action {
	case ActionClose:
		l.model.Close()
		l.dirty = true
		return
	case ActionPrevious, ActionNext:
		l.turnPage(c.t)
		return
	}
	st := l.ctl.Status()
	if st.Conversation.ID != c.conv {
		return
	}
	switch c.t.Action {
	case ActionAllow, ActionDeny:
		if !l.frame.Answerable(c.t.ApprovalID) || st.State != core.StateWaiting || !answerable(st.Pending, c.t.ApprovalID, l.now()) {
			return
		}
		if c.t.Action == ActionAllow && !samePayload(l.frame.Scene.Approval, l.model.View(), st.Pending) {
			return
		}
		l.model.Answer(c.t.ApprovalID, c.t.Action == ActionAllow)
	case ActionStop:
		if !st.State.Busy() {
			return
		}
		l.model.Stop()
	case ActionResume:
		if st.State != core.StatePaused {
			return
		}
		l.model.Resume()
	default:
		return
	}
	l.dirty = true
}
