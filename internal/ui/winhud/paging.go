package winhud

import (
	"errors"
	"log/slog"
	"time"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
)

// Paging shows a decision too long for the capsule one page at a time. The composer owns the
// pages: which one shows, which were seen, and when Allow may appear. The loop only brings it
// input and tells it when a page was really on screen. Paging never answers: Allow stays a
// deliberate click.

// Paging input arrives through a window's pointerSink like the mouse does. x carries the
// shortcut (a pageKey) or the wheel's signed delta.
const (
	pointerPageKey pointerKind = pointerLeave + 1 + iota
	pointerWheel
)

// pageKey is one of the two paging shortcuts. They are system-wide, because the HUD never has
// the keyboard focus, so they exist only while a decision with several pages is on screen.
type pageKey uint8

const (
	pageKeyPrevious pageKey = iota
	pageKeyNext
	pageKeys
)

// RegisterHotKey's modifiers and the virtual keys the shortcuts use (winuser.h).
const (
	modAlt      = 0x0001
	modControl  = 0x0002
	modNoRepeat = 0x4000 // a held key turns one page
	vkPageUp    = 0x21
	vkPageDown  = 0x22
)

// pageBinding is a shortcut: its chord in the key names the input tools use, the same chord as
// RegisterHotKey takes it, and what it does.
type pageBinding struct {
	chord    string
	mods, vk uint32
	action   Action
}

var pageBindings = [pageKeys]pageBinding{
	pageKeyPrevious: {"ctrl+alt+pageup", modControl | modAlt | modNoRepeat, vkPageUp, ActionPrevious},
	pageKeyNext:     {"ctrl+alt+pagedown", modControl | modAlt | modNoRepeat, vkPageDown, ActionNext},
}

// pageKeyOps registers the shortcuts to one window, on the UI thread.
type pageKeyOps interface {
	registerPageKey(k pageKey) error
	// unregisterPageKey gives the shortcut back; one that is not registered is no error.
	unregisterPageKey(k pageKey) error
}

const (
	// wheelNotch is WHEEL_DELTA: one step of a notched wheel. Finer wheels send fractions.
	wheelNotch = 120
	// maxPageConfirms bounds the attempts to confirm one page on screen while the compositor
	// fails, so a broken one cannot keep the loop busy. Paging input or a guard starts afresh.
	maxPageConfirms = 3
)

// pageTurn is a paging input waiting for settle, bound to what was on screen when it came.
type pageTurn struct {
	t    Target
	gen  uint64
	conv string
	turn int
	ok   bool
}

// pagingInput is the loop's side of paging, on the UI thread.
type pagingInput struct {
	keys   pageKeyOps // nil when the window has no shortcuts
	held   [pageKeys]bool
	tried  string // the decision registration was attempted for: a conflict is not retried in it
	warned string // the decision whose conflict was logged
	stuck  bool   // a failed release was logged

	shown *Frame // the frame since belongs to
	since uint64 // input stamped until then was meant for an earlier page or registration
	wheel int    // travel short of a notch
	turn  pageTurn

	confirmed *Frame       // seen on screen, and the composer told
	asked     *Frame       // the frame flushed answers for; nil once it left the screen
	askedGen  uint64       // the overlay generation then
	flushed   <-chan error // the compositor's answer, nil when none is due
	failures  int
}

// drop forgets input not yet acted on and lets confirmation start afresh.
func (p *pagingInput) drop() {
	p.turn, p.wheel, p.failures = pageTurn{}, 0, 0
}

// livePages reports a frame showing one of several pages of a decision still open.
func livePages(f *Frame) bool {
	return !f.Empty() && f.Page > 0 && f.Scene.HasApproval && f.Answerable(f.Scene.Approval.ID)
}

// pageTarget is the frame's own button for a, so a shortcut or the wheel does exactly what a
// click on it would.
func pageTarget(f *Frame, a Action) (Target, bool) {
	if !livePages(f) {
		return Target{}, false
	}
	for _, b := range f.Buttons {
		if b.Target.Action == a && b.Target.ApprovalID == f.Scene.Approval.ID {
			return b.Target, true
		}
	}
	return Target{}, false
}

// answerable reports whether the controller's pending question still takes an answer at now.
func answerable(p *core.Approval, id string, now time.Time) bool {
	return p != nil && p.ID == id && p.Outcome == core.ApprovalPending && (p.Expires.IsZero() || now.Before(p.Expires))
}

// samePayload reports whether the question on screen, the model's (which may have applied an
// event not drawn yet) and the controller's (which may be ahead of both) are one, to the
// letter. Allow covers exactly the text that was shown, not just a question with its ID.
func samePayload(shown layout.Approval, v hudmodel.View, p *core.Approval) bool {
	m := v.Approval
	return v.HasApproval && !m.Answered && !m.Expired &&
		shown.ID == m.ID && shown.Title == m.Title && shown.Detail == m.Detail && shown.Risk == m.Risk &&
		p.ID == m.ID && p.StepID == m.StepID && p.Title == m.Title && p.Detail == m.Detail && p.Risk == m.Risk
}

// pagesOnScreen reports that a page and a button to turn it are visible with no guard, so
// nothing pages text or presses a control the user cannot see.
func (l *hudLoop) pagesOnScreen() bool {
	if !livePages(l.frame) || !l.ov.inputAllowed() || !l.ov.onScreen(l.passive.ref) {
		return false
	}
	controls := false
	for _, tg := range l.targets {
		if !tg.inUse || (tg.t.Action != ActionPrevious && tg.t.Action != ActionNext) {
			continue
		}
		if !l.ov.onScreen(tg.ref) {
			return false
		}
		controls = true
	}
	return controls
}

// startPages connects paging to the capsule's window and to the guards.
func (l *hudLoop) startPages() {
	l.pages.keys, _ = l.passive.ops.(pageKeyOps)
	l.ov.onGuard(l.releasePageKeys)
}

// pageInput records a shortcut or a wheel step. Like pointer it runs inside the window
// procedure, so it turns no page itself; settle does.
func (l *hudLoop) pageInput(k pointerKind, x, _ int, at uint32) {
	if l.closed || l.inside {
		return
	}
	l.inside = true
	defer func() { l.inside = false }()
	l.checkGuard()
	p := &l.pages
	if when := stampTime(l.plat.inputClock(), at); when <= l.inputSince || when <= p.since || !l.pagesOnScreen() {
		return
	}
	var a Action
	switch k {
	case pointerPageKey:
		if x < 0 || x >= int(pageKeys) || !p.held[x] {
			return
		}
		a = pageBindings[x].action
	case pointerWheel:
		if (x > 0) != (p.wheel > 0) {
			p.wheel = 0 // turned back: the travel the other way does not count
		}
		p.wheel += x
		switch {
		case p.wheel >= wheelNotch:
			a = ActionPrevious
		case p.wheel <= -wheelNotch:
			a = ActionNext
		default:
			return
		}
		p.wheel = 0
	default:
		return
	}
	p.failures = 0
	t, ok := pageTarget(l.frame, a)
	if !ok {
		return
	}
	v := l.model.View()
	p.turn = pageTurn{t: t, gen: l.ov.inputGeneration(), conv: v.Conversation, turn: v.Turn, ok: true}
}

// runPageTurn acts on the recorded input if what it was meant for is still on screen.
func (l *hudLoop) runPageTurn() {
	p := l.pages.turn
	l.pages.turn = pageTurn{}
	if !p.ok || l.ov.inputGeneration() != p.gen {
		return
	}
	if v := l.model.View(); v.Conversation != p.conv || v.Turn != p.turn {
		return
	}
	l.turnPage(p.t)
}

// turnPage moves one page when it is on screen and the composer accepts t, which it checks
// against its own frame.
func (l *hudLoop) turnPage(t Target) {
	l.pages.failures = 0
	if l.painter != nil && l.pagesOnScreen() && l.painter.turnPage(t) {
		l.dirty = true
	}
}

// syncPages runs once the frame is on screen: it voids input meant for the previous one, holds
// the shortcuts exactly while pages can be turned, and has a new page confirmed.
func (l *hudLoop) syncPages() {
	p := &l.pages
	if l.frame != p.shown {
		p.drop()
		p.shown, p.since = l.frame, l.plat.inputClock()
		p.confirmed, p.asked = nil, nil
	}
	if !l.pagesOnScreen() {
		l.dropPageKeys()
		return
	}
	l.holdPageKeys(l.frame.Scene.Approval.ID)
	l.confirmPage()
}

// holdPageKeys registers both shortcuts, each on its own: one another app owns is logged once
// per decision and left alone, since the buttons do the same.
func (l *hudLoop) holdPageKeys(id string) {
	p := &l.pages
	if p.keys == nil || p.tried == id {
		return
	}
	p.tried = id
	for k := range pageKeys {
		if p.held[k] {
			continue
		}
		if err := p.keys.registerPageKey(k); err != nil {
			if p.warned != id {
				slog.Warn("winhud: paging shortcut unavailable, use the buttons", "keys", pageBindings[k].chord, "err", err)
			}
			continue
		}
		p.held[k] = true
	}
	if !p.held[pageKeyPrevious] || !p.held[pageKeyNext] {
		p.warned = id
	}
	p.since = l.plat.inputClock()
}

// releasePageKeys gives the shortcuts back. One Windows would not release stays recorded, so
// the next call tries again; a guard refuses to run until it succeeds.
func (l *hudLoop) releasePageKeys() error {
	p := &l.pages
	p.tried = ""
	var errs []error
	for k := range pageKeys {
		if !p.held[k] {
			continue
		}
		if err := p.keys.unregisterPageKey(k); err != nil {
			errs = append(errs, err)
			continue
		}
		p.held[k] = false
	}
	if len(errs) == 0 {
		p.stuck = false
	}
	return errors.Join(errs...)
}

// dropPageKeys releases the shortcuts where a failure must not stop the HUD: their input is
// ignored without a page to turn, and every later settle tries again.
func (l *hudLoop) dropPageKeys() {
	if err := l.releasePageKeys(); err != nil && !l.pages.stuck {
		l.pages.stuck = true
		slog.Warn("winhud: release the paging shortcuts", "err", err)
	}
}

// confirmPage asks the compositor to present what is on screen and leaves the answer for a later
// settle. One request at most is out: an answer still due for an earlier frame is taken first.
func (l *hudLoop) confirmPage() {
	p := &l.pages
	if p.confirmed == l.frame || p.flushed != nil || p.failures >= maxPageConfirms {
		return
	}
	p.asked, p.askedGen, p.flushed = l.frame, l.ov.inputGeneration(), l.ov.flushed()
}

// collectPage takes the compositor's answer if it came and marks the page as seen. It polls at
// the start of every settle, so it finds an answer whose wake was lost. The page counts only if
// nothing changed since it was asked about: the same frame, on screen with its controls, no
// change waiting to be drawn and no guard in between. Otherwise syncPages asks again.
func (l *hudLoop) collectPage() {
	p := &l.pages
	var err error
	select {
	case err = <-p.flushed: // a nil channel never answers
	default:
		return
	}
	f := p.asked
	p.asked, p.flushed = nil, nil
	if f == nil || f != l.frame || l.ov.inputGeneration() != p.askedGen {
		return
	}
	if err != nil {
		if p.failures++; p.failures == maxPageConfirms {
			slog.Warn("winhud: could not confirm a page of the question on screen", "err", err)
		}
		return
	}
	if l.dirty || l.placeDirty || l.displaysDirty || !l.pagesOnScreen() {
		return
	}
	p.confirmed = f
	if l.painter.markPresented(f) {
		l.dirty = true
	}
}

// closePages releases the shortcuts for good, before their window goes.
func (l *hudLoop) closePages() error {
	err := l.releasePageKeys()
	l.pages = pagingInput{}
	return err
}
