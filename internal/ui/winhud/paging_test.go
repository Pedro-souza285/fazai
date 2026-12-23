package winhud

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

func (o *loopOverlayFake) onGuard(release func() error) { o.release = release }
func (o *loopOverlayFake) onScreen(ref intent) bool {
	r := ref.(*loopRef)
	return o.allowed && !r.unregistered && r.ops.visible
}
func (o *loopOverlayFake) flushed() <-chan error {
	c := make(chan error, 1)
	o.flushes = append(o.flushes, c)
	return c
}

func (s *loopSurface) registerPageKey(k pageKey) error {
	s.keyTries++
	if s.keys[k] {
		*s.log = append(*s.log, "shortcut registered twice")
	}
	if s.keyErr[k] != nil {
		return s.keyErr[k]
	}
	s.keys[k] = true
	return nil
}

func (s *loopSurface) unregisterPageKey(k pageKey) error {
	if s.unkeyErr != nil {
		return s.unkeyErr
	}
	if s.destroyed {
		*s.log = append(*s.log, "shortcut released after its window")
	}
	s.keys[k] = false
	return nil
}

var (
	bothKeys = [pageKeys]bool{true, true}
	noKeys   [pageKeys]bool
)

// pagedWaiting is a question whose command takes several pages on the rig's monitor.
func pagedWaiting(id string) core.Status {
	st := loopWaiting(id, loopExpiry)
	var b strings.Builder
	for i := range 150 {
		b.WriteString("echo line " + strconv.Itoa(i) + "\n")
	}
	st.Pending.Detail = b.String()
	return st
}

func newPagedRig(t *testing.T) *loopRig {
	t.Helper()
	r := newLoopRig(t, pagedWaiting("q1"))
	r.wantPage(t, 1)
	return r
}

func (r *loopRig) wantPage(t *testing.T, n int) {
	t.Helper()
	if r.l.frame == nil || r.l.frame.Page != n {
		t.Fatalf("frame %+v, want page %d", r.l.frame, n)
	}
}

// flush answers the compositor flush the loop waits for, whose wake is lost.
func (r *loopRig) flush(err error) {
	waiting := r.ov.flushes
	r.ov.flushes = nil
	for _, c := range waiting {
		c <- err
	}
}

// confirm answers the flush and settles, as its wake makes the thread do.
func (r *loopRig) confirm(err error) {
	r.flush(err)
	r.l.settle()
}

func (r *loopRig) offers(a Action) bool {
	return slices.ContainsFunc(r.l.targets, func(tg *target) bool { return tg.inUse && tg.t.Action == a })
}

// key delivers a fresh WM_HOTKEY; wheel a fresh WM_MOUSEWHEEL to a button's window.
func (r *loopRig) key(k pageKey) {
	r.passive().in(pointerPageKey, int(k), 0, r.plat.stamp())
	r.l.settle()
}

func (r *loopRig) wheel(t *testing.T, delta int) {
	t.Helper()
	r.button(t, ActionDeny).ops.(*loopSurface).in(pointerWheel, delta, 0, r.plat.stamp())
	r.l.settle()
}

func TestEveryPageMustBeSeenBeforeADeliberateAllow(t *testing.T) {
	for name, next := range map[string]func(*testing.T, *loopRig){
		"button":   func(t *testing.T, r *loopRig) { r.click(r.button(t, ActionNext)) },
		"shortcut": func(_ *testing.T, r *loopRig) { r.key(pageKeyNext) },
		"wheel":    func(t *testing.T, r *loopRig) { r.wheel(t, -wheelNotch) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newPagedRig(t)
			page := 1
			for r.offers(ActionNext) {
				if r.offers(ActionAllow) {
					t.Fatalf("Allow offered on page %d before the last was seen", page)
				}
				r.confirm(nil)
				next(t, r)
				page++
				r.wantPage(t, page)
				if page > 50 {
					t.Fatal("the pages never end")
				}
			}
			if page < 3 {
				t.Fatalf("%d pages: the fixture is too short", page)
			}
			if r.offers(ActionAllow) {
				t.Fatal("Allow offered before the last page was confirmed on screen")
			}
			r.confirm(nil)
			if !r.offers(ActionAllow) {
				t.Fatal("no Allow after every page was seen")
			}
			// Paging on never answers.
			r.key(pageKeyNext)
			r.key(pageKeyPrevious)
			r.wantPage(t, page-1)
			wantLoopAnswers(t, r)
			r.click(r.button(t, ActionAllow))
			wantLoopAnswers(t, r, loopAnswer{"q1", true})
			r.noFailures(t)
		})
	}
}

func TestAPageCountsOnlyOnceConfirmedOnScreen(t *testing.T) {
	refused := func(t *testing.T, r *loopRig) {
		t.Helper()
		r.key(pageKeyNext)
		r.wantPage(t, 1)
	}
	t.Run("rendered only", func(t *testing.T) { refused(t, newPagedRig(t)) })
	t.Run("the compositor failed", func(t *testing.T) {
		r := newPagedRig(t)
		r.confirm(errFake)
		refused(t, r)
	})
	t.Run("a guard started and ended meanwhile", func(t *testing.T) {
		r := newPagedRig(t)
		r.ov.guard(true)
		r.ov.guard(false)
		r.confirm(nil)
		if len(r.ov.flushes) != 1 {
			t.Fatalf("%d flushes asked after the guard, want 1", len(r.ov.flushes))
		}
		refused(t, r)
		r.confirm(nil)
		r.key(pageKeyNext)
		r.wantPage(t, 2)
	})
	t.Run("a change waits to be drawn", func(t *testing.T) {
		r := newPagedRig(t)
		r.l.apply(core.Event{Kind: core.EvNotice, Text: "Something else"})
		r.confirm(nil)
		refused(t, r)
	})
	t.Run("nothing is asked under a guard", func(t *testing.T) {
		r := newPagedRig(t)
		r.ov.guard(true)
		r.confirm(nil)
		if len(r.ov.flushes) != 0 {
			t.Fatal("asked to confirm a page while a guard holds")
		}
	})
}

func TestConfirmationAttemptsAreBounded(t *testing.T) {
	r := newPagedRig(t)
	n := 0
	for len(r.ov.flushes) > 0 {
		if n++; n > 2*maxPageConfirms {
			t.Fatal("a failing compositor keeps the loop asking")
		}
		r.confirm(errFake)
	}
	if n != maxPageConfirms {
		t.Fatalf("%d attempts, want %d", n, maxPageConfirms)
	}
	// Trying to page on asks again.
	r.key(pageKeyNext)
	r.wantPage(t, 1)
	r.confirm(nil)
	r.key(pageKeyNext)
	r.wantPage(t, 2)
}

func TestShortcutsExistOnlyWhilePagesShow(t *testing.T) {
	want := func(t *testing.T, r *loopRig, keys [pageKeys]bool) {
		t.Helper()
		if got := r.passive().keys; got != keys {
			t.Fatalf("shortcuts %v, want %v", got, keys)
		}
	}
	resolved := core.Event{Kind: core.EvApprovalResolved, Approval: &core.Approval{ID: "q1"}}

	t.Run("a question on one page has none", func(t *testing.T) {
		r := newLoopRig(t, loopWaiting("q1", loopExpiry))
		want(t, r, noKeys)
		if r.passive().keyTries != 0 || len(r.ov.flushes) != 0 {
			t.Fatal("an unpaged question registered shortcuts or asked for confirmation")
		}
	})
	t.Run("resolved", func(t *testing.T) {
		r := newPagedRig(t)
		want(t, r, bothKeys)
		r.event(resolved, core.Event{Kind: core.EvState, State: core.StateActing})
		want(t, r, noKeys)
	})
	t.Run("denied", func(t *testing.T) {
		r := newPagedRig(t)
		r.click(r.button(t, ActionDeny))
		wantLoopAnswers(t, r, loopAnswer{"q1", false})
		want(t, r, noKeys)
	})
	t.Run("expired", func(t *testing.T) {
		r := newPagedRig(t)
		r.clock.t = loopExpiry
		r.l.timer()
		r.l.settle()
		want(t, r, noKeys)
	})
	t.Run("guarded", func(t *testing.T) {
		r := newPagedRig(t)
		r.ov.guard(true)
		if err := r.ov.release(); err != nil { // the overlay calls it before the guard takes hold
			t.Fatal(err)
		}
		want(t, r, noKeys)
		r.l.settle()
		want(t, r, noKeys)
		r.ov.guard(false)
		r.l.settle()
		want(t, r, bothKeys)
	})
	t.Run("the HUD hides after a failure", func(t *testing.T) {
		r := newPagedRig(t)
		if err := r.l.hideAll(); err != nil {
			t.Fatal(err)
		}
		want(t, r, noKeys)
	})
	t.Run("closed", func(t *testing.T) {
		r := newPagedRig(t)
		s := r.passive()
		if err := r.l.close(); err != nil {
			t.Fatal(err)
		}
		if s.keys != noKeys {
			t.Fatalf("shortcuts %v outlived the HUD", s.keys)
		}
		r.confirm(nil) // a late answer finds the loop closed
		r.noFailures(t)
	})
}

func TestAShortcutConflictLeavesTheOtherAndTheButtons(t *testing.T) {
	st := pagedWaiting("q1")
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	s := r.passive()
	s.keyErr[pageKeyNext] = errFake
	r.ctl.status = st
	r.event(core.Event{Kind: core.EvState, State: core.StateWaiting}, loopApprovalEvent(st))
	r.wantPage(t, 1)
	if s.keys != [pageKeys]bool{true, false} {
		t.Fatalf("shortcuts %v", s.keys)
	}
	tries := s.keyTries
	r.confirm(nil)
	r.key(pageKeyNext) // not ours: never acted on
	r.wantPage(t, 1)
	r.click(r.button(t, ActionNext))
	r.wantPage(t, 2)
	r.key(pageKeyPrevious)
	r.wantPage(t, 1)
	if s.keyTries != tries {
		t.Fatal("a refused shortcut was retried while the question showed")
	}
	r.noFailures(t)
}

func TestAShortcutThatWillNotGoFailsTheGuardAndIsRetried(t *testing.T) {
	r := newPagedRig(t)
	s := r.passive()
	s.unkeyErr = errFake
	if err := r.ov.release(); !errors.Is(err, errFake) {
		t.Fatalf("release before a guard: %v, want the failure", err)
	}
	r.ov.guard(true)
	r.l.settle()
	r.noFailures(t)
	r.key(pageKeyNext) // still registered, but ignored under the guard
	r.wantPage(t, 1)
	s.unkeyErr = nil
	r.l.settle()
	if s.keys != noKeys {
		t.Fatal("a failed release was not retried")
	}
}

func TestStalePagingInputIsDropped(t *testing.T) {
	send := func(r *loopRig, at uint32) {
		r.passive().in(pointerPageKey, int(pageKeyNext), 0, at)
		r.l.settle()
	}
	t.Run("from before the page", func(t *testing.T) {
		r := newPagedRig(t)
		r.confirm(nil)
		old := r.plat.stamp()
		r.key(pageKeyNext)
		r.confirm(nil)
		send(r, old)
		r.wantPage(t, 2)
	})
	t.Run("from before a guard", func(t *testing.T) {
		r := newPagedRig(t)
		r.confirm(nil)
		old := r.plat.stamp()
		r.ov.guard(true)
		r.l.settle()
		r.ov.guard(false)
		r.l.settle()
		send(r, old)
		r.wantPage(t, 1)
	})
	t.Run("recorded, then guarded before settle", func(t *testing.T) {
		r := newPagedRig(t)
		r.confirm(nil)
		r.passive().in(pointerPageKey, int(pageKeyNext), 0, r.plat.stamp())
		r.ov.guard(true)
		r.ov.guard(false)
		r.l.settle()
		r.wantPage(t, 1)
	})
	t.Run("recorded, then the question replaced", func(t *testing.T) {
		r := newPagedRig(t)
		r.confirm(nil)
		old := r.plat.stamp()
		r.passive().in(pointerPageKey, int(pageKeyNext), 0, r.plat.stamp())
		r.replace("q1", pagedWaiting("q2"))
		r.wantPage(t, 1)
		r.confirm(nil)
		send(r, old)
		r.wantPage(t, 1)
		if r.offers(ActionAllow) {
			t.Fatal("pages seen of one question counted for another")
		}
	})
	t.Run("after release", func(t *testing.T) {
		r := newPagedRig(t)
		r.confirm(nil)
		if err := r.ov.release(); err != nil {
			t.Fatal(err)
		}
		r.passive().in(pointerPageKey, int(pageKeyNext), 0, r.plat.stamp())
		r.l.runPageTurn()
		if r.l.dirty {
			t.Fatal("a shortcut already given back turned a page")
		}
	})
}

// replace resolves the question on screen and asks st's, all in one delivery.
func (r *loopRig) replace(old string, st core.Status) {
	r.ctl.status = st
	r.event(core.Event{Kind: core.EvApprovalResolved, Approval: &core.Approval{ID: old}},
		core.Event{Kind: core.EvState, State: core.StateActing},
		core.Event{Kind: core.EvState, State: core.StateWaiting}, loopApprovalEvent(st))
}

func TestALostWakeDelaysAConfirmationButNeverBlocksIt(t *testing.T) {
	t.Run("the next settle finds it", func(t *testing.T) {
		r := newPagedRig(t)
		r.flush(nil)
		r.key(pageKeyNext) // any later work settles, and the page counts first
		r.wantPage(t, 2)
	})
	t.Run("a new question is confirmed on its own", func(t *testing.T) {
		r := newPagedRig(t)
		first := r.l.frame
		r.flush(nil)
		r.replace("q1", pagedWaiting("q2"))
		r.wantPage(t, 1)
		if r.l.pages.confirmed == first || r.l.pages.asked == first {
			t.Fatal("the old question's frame is still referenced")
		}
		r.key(pageKeyNext)
		r.wantPage(t, 1) // the first question's answer did not count for this one
		r.confirm(nil)
		r.key(pageKeyNext)
		r.wantPage(t, 2)
	})
	t.Run("an answer due for an old question does not block a new one", func(t *testing.T) {
		r := newPagedRig(t)
		r.replace("q1", pagedWaiting("q2"))
		if len(r.ov.flushes) != 1 {
			t.Fatalf("%d flushes out at once, want 1", len(r.ov.flushes))
		}
		r.confirm(errFake) // the old one's
		r.key(pageKeyNext)
		r.wantPage(t, 1)
		r.confirm(nil)
		r.key(pageKeyNext)
		r.wantPage(t, 2)
	})
}

func TestNothingPagesWithoutVisibleControls(t *testing.T) {
	r := newPagedRig(t)
	r.confirm(nil)
	next := r.button(t, ActionNext).ops.(*loopSurface)
	next.visible = false
	r.key(pageKeyNext)
	r.wantPage(t, 1)
	if r.passive().keys != noKeys {
		t.Fatal("shortcuts held while Next is hidden")
	}
	r.wheel(t, -wheelNotch)
	r.wantPage(t, 1)
	next.visible = true
	r.l.settle()
	r.key(pageKeyNext)
	r.wantPage(t, 2)
}

func TestAPressBeforeAPageTurnClicksNothingAfterIt(t *testing.T) {
	r := newPagedRig(t)
	r.confirm(nil)
	r.key(pageKeyNext)
	r.confirm(nil)
	r.wantPage(t, 2)
	next := r.button(t, ActionNext)
	in := next.ops.(*loopSurface).in

	// Pressed on page 2, released on page 1.
	r.input(next, pointerDown, 2, 2)
	queued := r.plat.stamp()
	r.key(pageKeyPrevious)
	r.wantPage(t, 1)
	r.confirm(nil)
	r.input(r.button(t, ActionNext), pointerUp, 2, 2)
	r.wantPage(t, 1)

	// A press still queued from page 2 and a fresh release.
	in(pointerDown, 2, 2, queued)
	in(pointerUp, 2, 2, r.plat.stamp())
	r.l.settle()
	r.wantPage(t, 1)
	r.click(r.button(t, ActionNext))
	r.wantPage(t, 2)
}

func TestShortcutsAreTriedAgainForANewQuestion(t *testing.T) {
	r := newLoopRig(t, core.Status{State: core.StateThinking})
	s := r.passive()
	s.keyErr[pageKeyNext] = errFake
	r.ctl.status = pagedWaiting("q1")
	r.event(core.Event{Kind: core.EvState, State: core.StateWaiting}, loopApprovalEvent(r.ctl.status))
	if s.keys != [pageKeys]bool{true, false} {
		t.Fatalf("shortcuts %v with a conflict", s.keys)
	}
	s.keyErr[pageKeyNext] = nil // the other app let go
	r.l.settle()
	if s.keys != [pageKeys]bool{true, false} {
		t.Fatal("retried within the same question")
	}
	r.replace("q1", pagedWaiting("q2"))
	if s.keys != bothKeys {
		t.Fatalf("shortcuts %v for the new question, want both", s.keys)
	}
	r.noFailures(t)
}

func TestWheelTurnsOnePagePerNotch(t *testing.T) {
	r := newPagedRig(t)
	r.confirm(nil)
	r.wheel(t, -wheelNotch/2)
	r.wantPage(t, 1)
	r.wheel(t, wheelNotch/2) // turned back: starts over
	r.wheel(t, -wheelNotch/2)
	r.wantPage(t, 1)
	r.wheel(t, -wheelNotch/2)
	r.wantPage(t, 2)
	r.confirm(nil)
	r.wheel(t, wheelNotch)
	r.wantPage(t, 1)
	r.wheel(t, -5*wheelNotch) // a flick is still one page
	r.wantPage(t, 2)
}

func TestAllowNeedsTheExactTextShown(t *testing.T) {
	for name, change := range map[string]func(*core.Approval){
		"title":  func(a *core.Approval) { a.Title += " " },
		"detail": func(a *core.Approval) { a.Detail += "; rm -r x" },
		"risk":   func(a *core.Approval) { a.Risk = "" },
		"step":   func(a *core.Approval) { a.StepID = "s-other" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newLoopRig(t, loopWaiting("q1", loopExpiry))
			changed := *r.ctl.status.Pending
			change(&changed)
			r.ctl.status.Pending = &changed
			r.click(r.button(t, ActionAllow))
			wantLoopAnswers(t, r)
			r.click(r.button(t, ActionDeny))
			wantLoopAnswers(t, r, loopAnswer{"q1", false})
		})
	}
}

func TestAResolvedOrExpiredPendingTakesNoAnswer(t *testing.T) {
	for name, change := range map[string]func(*core.Approval){
		"resolved":       func(a *core.Approval) { a.Outcome = core.ApprovalAllowed },
		"expired":        func(a *core.Approval) { a.Outcome = core.ApprovalExpired },
		"past its limit": func(a *core.Approval) { a.Expires = loopExpiry.AddDate(-1, 0, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newLoopRig(t, loopWaiting("q1", loopExpiry))
			changed := *r.ctl.status.Pending
			change(&changed)
			r.ctl.status.Pending = &changed
			r.click(r.button(t, ActionAllow))
			r.click(r.button(t, ActionDeny))
			wantLoopAnswers(t, r)
		})
	}
}

// The model already holds another command under the same ID, but the click was on the old one.
func TestAllowIsVoidWhenTheQuestionChangesBeforeSettle(t *testing.T) {
	r := newLoopRig(t, loopWaiting("q1", loopExpiry))
	in := r.button(t, ActionAllow).ops.(*loopSurface).in
	in(pointerDown, 2, 2, r.plat.stamp())
	in(pointerUp, 2, 2, r.plat.stamp())
	st := loopWaiting("q1", loopExpiry)
	st.Pending.Detail = "echo something else"
	r.ctl.status = st
	r.event(loopApprovalEvent(st))
	wantLoopAnswers(t, r)
}

// The chords must mean the keys the input tools mean by the same names, and page only.
func TestPageBindingsMatchTheKeyNames(t *testing.T) {
	// Spelled out in winuser.h's numbers, not the package's constants: MOD_NOREPEAT |
	// MOD_CONTROL | MOD_ALT with VK_PRIOR and VK_NEXT.
	exact := [pageKeys]pageBinding{
		pageKeyPrevious: {chord: "ctrl+alt+pageup", mods: 0x4003, vk: 0x21, action: ActionPrevious},
		pageKeyNext:     {chord: "ctrl+alt+pagedown", mods: 0x4003, vk: 0x22, action: ActionNext},
	}
	if pageBindings != exact {
		t.Errorf("bindings %+v, want %+v", pageBindings, exact)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "../../desktop/win32/keys.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	consts, tokens := map[string]string{}, map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			if len(n.Names) == 1 && len(n.Values) == 1 {
				if v, ok := n.Values[0].(*ast.BasicLit); ok {
					consts[n.Names[0].Name] = v.Value
				}
			}
		case *ast.KeyValueExpr:
			k, kok := n.Key.(*ast.BasicLit)
			v, vok := n.Value.(*ast.Ident)
			if kok && vok {
				name, err := strconv.Unquote(k.Value)
				if err != nil {
					t.Fatal(err)
				}
				tokens[name] = v.Name
			}
		}
		return true
	})
	mods := map[string]uint32{"ctrl": modControl, "alt": modAlt}
	seen := map[string]bool{}
	for k, b := range pageBindings {
		if b.action != ActionPrevious && b.action != ActionNext {
			t.Errorf("shortcut %d does %v: the keyboard only turns pages", k, b.action)
		}
		if seen[b.chord] {
			t.Errorf("%s is bound twice", b.chord)
		}
		seen[b.chord] = true
		parts := strings.Split(b.chord, "+")
		want := uint32(modNoRepeat)
		for _, m := range parts[:len(parts)-1] {
			if mods[m] == 0 {
				t.Errorf("%s: unknown modifier %q", b.chord, m)
			}
			want |= mods[m]
		}
		if b.mods != want {
			t.Errorf("%s has modifiers %#x, want %#x", b.chord, b.mods, want)
		}
		vk, err := strconv.ParseUint(consts[tokens[parts[len(parts)-1]]], 0, 32)
		if err != nil || uint32(vk) != b.vk {
			t.Errorf("%s has key %#x, the input tools use %#x (%v)", b.chord, b.vk, vk, err)
		}
	}
}

func TestAGuardRunsOnlyAfterTheShortcutsAreReleased(t *testing.T) {
	for _, k := range []guardKind{guardCapture, guardPointer} {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			released := 0
			var fail error
			r.o.onGuard(func() error {
				if r.o.held[k] {
					t.Error("released only after the guard took hold")
				}
				released++
				return fail
			})
			g := startGuard(r.o, context.Background(), k, nil)
			g.enter(t, r.loop)
			if released != 1 {
				t.Fatalf("released %d times before the callback, want 1", released)
			}
			if err := g.finish(t, r.loop); err != nil {
				t.Fatal(err)
			}
			fail = errFake
			g = startGuard(r.o, context.Background(), k, nil)
			if err := g.wait(t, r.loop); !errors.Is(err, errFake) || g.ran.Load() {
				t.Fatalf("a failed release gave %v, callback ran %v", err, g.ran.Load())
			}
			if !r.o.inputAllowed() {
				t.Fatal("the refused guard was not undone")
			}
		})
	}
}

func TestOnScreenNeedsAVisibleSurfaceAndNoGuard(t *testing.T) {
	r := newRig(t)
	s, ref := r.shown(t, rolePassive)
	if !r.o.onScreen(ref) {
		t.Fatal("a shown surface is not on screen")
	}
	if err := ref.setIntended(false); err != nil {
		t.Fatal(err)
	}
	if r.o.onScreen(ref) {
		t.Fatal("a hidden surface is on screen")
	}
	if err := ref.setIntended(true); err != nil {
		t.Fatal(err)
	}
	g := startGuard(r.o, context.Background(), guardCapture, nil)
	g.enter(t, r.loop)
	if !s.visible {
		t.Fatal("setup: the excluded surface was hidden")
	}
	if r.o.onScreen(ref) {
		t.Fatal("on screen under a guard")
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if err := ref.unregister(); err != nil {
		t.Fatal(err)
	}
	if r.o.onScreen(ref) {
		t.Fatal("an unregistered surface is on screen")
	}
}

func TestFlushedAnswersWithoutItsWake(t *testing.T) {
	t.Run("woken", func(t *testing.T) {
		r := newRig(t)
		res := r.o.flushed()
		r.loop.waitQueued(t, 1)
		if err := recvErr(t, res); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the flush failed", func(t *testing.T) {
		r := newRig(t)
		r.plat.failFlush(errFake)
		if err := recvErr(t, r.o.flushed()); !errors.Is(err, errFake) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("the wake failed", func(t *testing.T) {
		r := newRig(t)
		r.loop.failPosts(errFake)
		if err := recvErr(t, r.o.flushed()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("closed during the flush", func(t *testing.T) {
		r := newRig(t)
		gate := make(chan struct{})
		r.plat.setGate(gate)
		res := r.o.flushed()
		send(t, gate) // the flush is running, so it ends by itself
		if err := r.o.close(); err != nil {
			t.Fatal(err)
		}
		if err := recvErr(t, res); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("closed before", func(t *testing.T) {
		r := newRig(t)
		if err := r.o.close(); err != nil {
			t.Fatal(err)
		}
		if err := recvErr(t, r.o.flushed()); !errors.Is(err, errOverlayClosed) {
			t.Fatalf("got %v", err)
		}
		if _, n := r.plat.counts(); n != 0 {
			t.Fatal("flushed for a closed overlay")
		}
	})
}
