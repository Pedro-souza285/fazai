package winhud

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestOverlayNeedsEveryDependency(t *testing.T) {
	if _, err := newOverlay(overlayDeps{}); err == nil {
		t.Fatal("newOverlay accepted missing dependencies")
	}
}

// held runs a guard of kind k until its fn is entered.
func (r *testRig) held(t *testing.T, ctx context.Context, k guardKind, fnErr error) *guardRun {
	t.Helper()
	g := startGuard(r.o, ctx, k, fnErr)
	g.enter(t, r.loop)
	return g
}

func TestCaptureWithExclusionKeepsSurfacesUp(t *testing.T) {
	r := newRig(t)
	hud, _ := r.shown(t, roleInteractive)
	hidden := r.surface()
	if _, err := r.o.register(rolePassive, hidden); err != nil {
		t.Fatal(err)
	}
	g := r.held(t, context.Background(), guardCapture, nil)
	if !hud.visible || hidden.visible {
		t.Fatalf("during capture: hud visible %v, hidden visible %v", hud.visible, hidden.visible)
	}
	if _, f := r.plat.counts(); f != 1 {
		t.Fatalf("flushes before fn = %d, want 1", f)
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !hud.visible || hidden.visible {
		t.Fatal("restoration changed visibility")
	}
}

func TestCaptureHidesEverythingWhenAnyExclusionFails(t *testing.T) {
	r := newRig(t)
	a, _ := r.shown(t, roleInteractive)
	b, _ := r.shown(t, rolePassive)
	r.plat.failExcluding(b.h, errFake)
	g := r.held(t, context.Background(), guardCapture, nil)
	if _, f := r.plat.counts(); a.visible || b.visible || f != 1 {
		t.Fatalf("a %v b %v flushes %d: want all hidden and one flush", a.visible, b.visible, f)
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !a.visible || !b.visible {
		t.Fatal("surfaces not restored")
	}
}

func TestFlushRunsOffTheUIThreadBeforeFn(t *testing.T) {
	for _, k := range []guardKind{guardCapture, guardPointer} {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			hud, _ := r.shown(t, roleInteractive)
			r.plat.failExcluding(hud.h, errFake)
			gate := make(chan struct{})
			r.plat.setGate(gate)
			g := startGuard(r.o, context.Background(), k, nil)
			r.loop.waitQueued(t, 1)
			// The apply pass returns without waiting for the compositor.
			if n := r.loop.pump(); n != 1 {
				t.Fatalf("pumped %d calls", n)
			}
			time.Sleep(20 * time.Millisecond)
			r.loop.pump()
			if g.ran.Load() {
				t.Fatal("fn ran before the flush completed")
			}
			send(t, gate)
			r.plat.setGate(nil)
			g.enter(t, r.loop)
			if _, f := r.plat.counts(); f != 1 {
				t.Fatalf("flushes = %d, want 1", f)
			}
			if err := g.finish(t, r.loop); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecheckCatchesSurfacesThatChangedDuringTheFlush(t *testing.T) {
	for _, k := range []guardKind{guardCapture, guardPointer} {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			hud, _ := r.shown(t, roleInteractive)
			gate := make(chan struct{})
			r.plat.setGate(gate)
			g := startGuard(r.o, context.Background(), k, nil)
			r.loop.waitQueued(t, 1)
			r.loop.pump()
			if !hud.visible {
				t.Fatal("hidden although protected")
			}
			// Midway the surface loses its exclusion or its transparency.
			if k == guardCapture {
				r.plat.failExcluding(hud.h, errFake)
			} else {
				hud.passErr = errFake
			}
			send(t, gate)
			r.loop.waitQueued(t, 1)
			r.loop.pump() // recheck hides and flushes again
			if hud.visible {
				t.Fatal("recheck left an unprotected surface on screen")
			}
			if g.ran.Load() {
				t.Fatal("fn ran before the second flush")
			}
			send(t, gate)
			r.plat.setGate(nil)
			g.enter(t, r.loop)
			if _, f := r.plat.counts(); f != 2 {
				t.Fatalf("flushes = %d, want 2", f)
			}
			hud.passErr = nil
			r.plat.failExcluding(hud.h, nil)
			if err := g.finish(t, r.loop); err != nil {
				t.Fatal(err)
			}
			if !hud.visible {
				t.Fatal("not restored")
			}
		})
	}
}

func TestGuardNeverRunsFnWhenProtectionFails(t *testing.T) {
	for _, tc := range []struct {
		name  string
		k     guardKind
		setup func(r *testRig, s *fakeSurface)
	}{
		{"capture flush", guardCapture, func(r *testRig, s *fakeSurface) { r.plat.failFlush(errFake) }},
		{"pointer flush", guardPointer, func(r *testRig, s *fakeSurface) { r.plat.failFlush(errFake) }},
		{"capture hide", guardCapture, func(r *testRig, s *fakeSurface) {
			r.plat.failExcluding(s.h, errFake)
			s.visErr = errFake
		}},
		{"pointer hide", guardPointer, func(r *testRig, s *fakeSurface) {
			s.passErr = errFake
			s.visErr = errFake
		}},
		{"pointer fallback flush", guardPointer, func(r *testRig, s *fakeSurface) {
			s.passErr = errFake
			r.plat.failFlush(errFake)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			s, _ := r.shown(t, roleInteractive)
			tc.setup(r, s)
			g := startGuard(r.o, context.Background(), tc.k, nil)
			// The restoration pass runs with the failures still injected, so it may fail too.
			err := g.wait(t, r.loop)
			if !errors.Is(err, errFake) {
				t.Fatalf("err = %v, want the failure", err)
			}
			if g.ran.Load() {
				t.Fatal("fn ran without protection")
			}
			// Whatever the pass could not restore, the next tick does.
			s.visErr, s.passErr = nil, nil
			r.plat.failFlush(nil)
			if _, terr := r.o.tick(r.clock.now()); terr != nil {
				t.Fatal(terr)
			}
			if !s.visible || s.pass || !r.o.inputAllowed() {
				t.Fatalf("visible %v pass %v: not restored after the failure", s.visible, s.pass)
			}
		})
	}
}

func TestPointerGuardUsesTransparency(t *testing.T) {
	r := newRig(t)
	hud, _ := r.shown(t, roleInteractive)
	pass, _ := r.shown(t, rolePassive)
	g := r.held(t, context.Background(), guardPointer, nil)
	if !hud.pass || !pass.pass || !hud.visible {
		t.Fatalf("hud pass %v visible %v, passive pass %v", hud.pass, hud.visible, pass.pass)
	}
	if _, f := r.plat.counts(); f != 1 {
		t.Fatalf("flushes = %d: a transparency change is flushed too", f)
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if hud.pass || !pass.pass {
		t.Fatalf("after: hud pass %v (want false), passive pass %v (want true)", hud.pass, pass.pass)
	}
}

func TestPointerGuardHidesWhenTransparencyFails(t *testing.T) {
	r := newRig(t)
	hud, _ := r.shown(t, roleInteractive)
	hud.passErr = errFake
	g := r.held(t, context.Background(), guardPointer, nil)
	if _, f := r.plat.counts(); hud.visible || f != 1 {
		t.Fatalf("visible %v flushes %d: want hidden and flushed", hud.visible, f)
	}
	hud.passErr = nil
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !hud.visible || hud.pass {
		t.Fatal("not restored")
	}
}

func TestNestedGuardsShareOneAcquisition(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake) // hide mode, so visibility shows the shared hold
	g1 := r.held(t, context.Background(), guardCapture, nil)
	g2 := startGuard(r.o, context.Background(), guardCapture, nil)
	g2.enter(t, r.loop)
	if _, f := r.plat.counts(); r.loop.queued() != 0 || f != 1 {
		t.Fatalf("second caller queued %d and flushed %d times, want to join", r.loop.queued(), f)
	}
	close(g1.proceed)
	if err := recvErr(t, g1.result); err != nil {
		t.Fatal(err)
	}
	r.loop.pump()
	if s.visible {
		t.Fatal("restored while a caller still holds the guard")
	}
	if err := g2.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !s.visible {
		t.Fatal("not restored after the last release")
	}
}

func TestMixedGuardsAreIndependent(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake)
	gc := r.held(t, context.Background(), guardCapture, nil)
	gp := r.held(t, context.Background(), guardPointer, nil)
	if s.visible || !s.pass {
		t.Fatal("both guards should hold the surface")
	}
	if err := gc.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	// Transparency confirmed, so the pointer guard lets it back on screen, still ignoring input.
	if !s.visible || !s.pass {
		t.Fatal("capture restoration undid the pointer guard")
	}
	if err := gp.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !s.visible || s.pass {
		t.Fatal("not restored after both guards")
	}
}

func TestFailedInitialPostNeedsNoRestoration(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.loop.failPosts(errFake)
	err := r.o.HideForCapture(context.Background(), func() error {
		t.Error("fn ran")
		return nil
	})
	if !errors.Is(err, errFake) {
		t.Fatalf("err = %v, want the post failure", err)
	}
	r.loop.failPosts(nil)
	if r.loop.queued() != 0 || r.o.guards[guardCapture].owed || !r.o.inputAllowed() {
		t.Fatal("a guard that changed nothing left a restoration owed")
	}
	if !s.visible {
		t.Fatal("surface changed")
	}
	// The overlay stays usable.
	g := r.held(t, context.Background(), guardCapture, nil)
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
}

func TestFailedRestorationPostIsReportedAndRetried(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake)
	g := r.held(t, context.Background(), guardCapture, nil)
	r.loop.failPosts(errFake)
	if err := g.finish(t, r.loop); !errors.Is(err, errFake) {
		t.Fatalf("err = %v, want the restoration post failure", err)
	}
	if s.visible || r.o.inputAllowed() {
		t.Fatal("restored without a pass")
	}
	r.loop.failPosts(nil)
	start := r.clock.now()
	next, err := r.o.tick(start)
	if err != nil {
		t.Fatal(err)
	}
	if !s.visible || !r.o.inputAllowed() || !next.IsZero() {
		t.Fatalf("visible %v next %v: tick did not settle the owed restoration", s.visible, next)
	}
}

func TestFailedRestorationIsReportedAndRetried(t *testing.T) {
	for _, k := range []guardKind{guardCapture, guardPointer} {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			s, _ := r.shown(t, roleInteractive)
			r.plat.failExcluding(s.h, errFake)
			g := r.held(t, context.Background(), k, nil)
			if k == guardCapture {
				s.visErr = errFake
			} else {
				s.passErr = errFake
			}
			if err := g.finish(t, r.loop); !errors.Is(err, errFake) {
				t.Fatalf("err = %v, want the restoration failure", err)
			}
			now := r.clock.now()
			next, err := r.o.tick(now)
			if !errors.Is(err, errFake) || !errors.Is(err, errRestoreRetry) || !onlyWarnings(err) || !next.Equal(now.Add(restoreRetry)) {
				t.Fatalf("tick: err %v next %v, want the failure and a retry", err, next)
			}
			if r.o.inputAllowed() {
				t.Fatal("input allowed with a restoration owed")
			}
			s.visErr, s.passErr = nil, nil
			if next, err = r.o.tick(now.Add(restoreRetry)); err != nil || !next.IsZero() {
				t.Fatalf("retry: err %v next %v", err, next)
			}
			if !s.visible || s.pass || !r.o.inputAllowed() {
				t.Fatalf("visible %v pass %v: retry did not restore", s.visible, s.pass)
			}
		})
	}
}

func TestCancelBeforeAcquisitionAppliesNothing(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake)
	ctx, cancel := context.WithCancel(context.Background())
	g := startGuard(r.o, ctx, guardCapture, nil)
	r.loop.waitQueued(t, 1)
	cancel()
	// Nothing is pumped until the caller left: its acquisition must then apply nothing.
	if err := recvErr(t, g.result); !errors.Is(err, context.Canceled) || g.ran.Load() {
		t.Fatalf("err %v ran %v: want cancellation and no fn", err, g.ran.Load())
	}
	r.loop.pump()
	if _, f := r.plat.counts(); !s.visible || f != 0 {
		t.Fatalf("visible %v flushes %d: a superseded acquisition applied", s.visible, f)
	}
	if !r.o.inputAllowed() {
		t.Fatal("restoration still owed")
	}
}

func TestCancelDuringFlushNeverRunsFn(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake)
	gate := make(chan struct{})
	r.plat.setGate(gate)
	ctx, cancel := context.WithCancel(context.Background())
	g := startGuard(r.o, ctx, guardCapture, nil)
	r.loop.waitQueued(t, 1)
	r.loop.pump()
	cancel()
	if err := recvErr(t, g.result); !errors.Is(err, context.Canceled) || g.ran.Load() {
		t.Fatalf("err %v ran %v", err, g.ran.Load())
	}
	r.loop.pump() // restoration
	close(gate)   // the stale flush completes and queues a recheck for a released session
	r.plat.setGate(nil)
	deadline := time.Now().Add(testWait)
	for r.loop.queued() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	r.loop.pump()
	if !s.visible || !r.o.inputAllowed() {
		t.Fatal("a stale completion undid the restoration")
	}
}

func TestLateCancellation(t *testing.T) {
	for _, tc := range []struct {
		k    guardKind
		want error
	}{
		// Capture reports the cancellation, as the Linux coordinator does; pointer input that
		// was delivered keeps its success.
		{guardCapture, context.Canceled},
		{guardPointer, nil},
	} {
		t.Run(tc.k.String(), func(t *testing.T) {
			r := newRig(t)
			s, _ := r.shown(t, roleInteractive)
			r.plat.failExcluding(s.h, errFake)
			ctx, cancel := context.WithCancel(context.Background())
			g := r.held(t, ctx, tc.k, nil)
			cancel()
			close(g.proceed)
			// Restoration is queued but not run when the caller leaves.
			if err := recvErr(t, g.result); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			r.loop.pump()
			if !s.visible || s.pass {
				t.Fatal("restoration did not run after the caller left")
			}
		})
	}
}

func TestLateShutdownOfACapture(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	g := r.held(t, context.Background(), guardCapture, nil)
	close(r.loop.done)
	close(g.proceed)
	if err := recvErr(t, g.result); !errors.Is(err, errOverlayStopped) {
		t.Fatalf("err = %v, want the stop after a capture", err)
	}
}

func TestFnErrorStillRestores(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake)
	fnErr := errors.New("capture failed")
	g := r.held(t, context.Background(), guardCapture, fnErr)
	if err := g.finish(t, r.loop); !errors.Is(err, fnErr) {
		t.Fatalf("err = %v, want fn's", err)
	}
	if !s.visible {
		t.Fatal("not restored after fn failed")
	}
}

func TestLoopStopWakesWaiters(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	g := startGuard(r.o, context.Background(), guardCapture, nil)
	r.loop.waitQueued(t, 1)
	close(r.loop.done)
	if err := recvErr(t, g.result); !errors.Is(err, errOverlayStopped) || g.ran.Load() {
		t.Fatalf("err %v ran %v: want the stop and no fn", err, g.ran.Load())
	}
}

func TestCloseFailsWaitersAndLaterGuards(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	g := startGuard(r.o, context.Background(), guardPointer, nil)
	r.loop.waitQueued(t, 1)
	if err := r.o.close(); err != nil {
		t.Fatal(err)
	}
	if err := g.wait(t, r.loop); !errors.Is(err, errOverlayClosed) || g.ran.Load() {
		t.Fatalf("err %v ran %v: want closed and no fn", err, g.ran.Load())
	}
	if err := r.o.HideForCapture(context.Background(), func() error { return nil }); !errors.Is(err, errOverlayClosed) {
		t.Fatalf("guard after close: %v", err)
	}
	if err := r.o.close(); err != nil {
		t.Fatal("second close:", err)
	}
	if r.o.Annotate(testRect()) != "" {
		t.Fatal("annotate after close returned an id")
	}
	if r.o.inputAllowed() {
		t.Fatal("input allowed after close")
	}
}

func TestSurfacesRegisteredDuringCaptureStayHidden(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	g := r.held(t, context.Background(), guardCapture, nil)
	late, _ := r.shown(t, roleInteractive)
	if late.visible {
		t.Fatal("a surface made during a capture appeared in it")
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !late.visible {
		t.Fatal("late surface not shown after the capture")
	}
}

func TestSurfacesRegisteredDuringPointerGuardIgnoreInput(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	g := r.held(t, context.Background(), guardPointer, nil)
	ok, _ := r.shown(t, roleInteractive)
	bad := r.surface()
	bad.passErr = errFake
	ref, err := r.o.register(roleInteractive, bad)
	if err != nil {
		t.Fatal(err)
	}
	if err := ref.setIntended(true); err != nil {
		t.Fatal(err)
	}
	if !ok.pass || !ok.visible {
		t.Fatal("late surface not transparent")
	}
	if bad.visible {
		t.Fatal("late surface that cannot be transparent was shown")
	}
	bad.passErr = nil
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if ok.pass || bad.pass || !bad.visible {
		t.Fatal("late surfaces not restored")
	}
}

func TestRestorationNeverUndoesANewerSession(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	r.plat.failExcluding(s.h, errFake)
	g1 := r.held(t, context.Background(), guardCapture, nil)
	close(g1.proceed)
	r.loop.waitQueued(t, 1) // g1's restoration, not yet run
	g2 := startGuard(r.o, context.Background(), guardCapture, nil)
	r.loop.waitQueued(t, 2) // then g2's acquisition
	r.loop.pump()
	if err := recvErr(t, g1.result); err != nil {
		t.Fatal(err)
	}
	if s.visible {
		t.Fatal("stale restoration showed a surface before a newer capture")
	}
	g2.enter(t, r.loop)
	if s.visible {
		t.Fatal("surface shown during a newer capture")
	}
	if err := g2.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !s.visible {
		t.Fatal("not restored")
	}
}

func TestLatestIntentWinsAtRestoration(t *testing.T) {
	r := newRig(t)
	up, upRef := r.shown(t, roleInteractive)
	down := r.surface()
	downRef, err := r.o.register(roleInteractive, down)
	if err != nil {
		t.Fatal(err)
	}
	r.plat.failExcluding(up.h, errFake)
	g := r.held(t, context.Background(), guardCapture, nil)
	if err := upRef.setIntended(false); err != nil {
		t.Fatal(err)
	}
	if err := downRef.setIntended(true); err != nil {
		t.Fatal(err)
	}
	if down.visible {
		t.Fatal("shown during the capture")
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if up.visible || !down.visible {
		t.Fatalf("up %v down %v: want the latest intent", up.visible, down.visible)
	}
}

func TestInputGenerationSpansEveryGuardCycle(t *testing.T) {
	for _, k := range []guardKind{guardCapture, guardPointer} {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			r.shown(t, roleInteractive)
			gen0 := r.o.inputGeneration()
			if !r.o.inputAllowed() {
				t.Fatal("input refused with no guard")
			}
			g := startGuard(r.o, context.Background(), k, nil)
			r.loop.waitQueued(t, 1)
			// Counted but not yet applied: presses are already refused.
			if r.o.inputAllowed() {
				t.Fatal("input allowed while a guard is being acquired")
			}
			gen1 := r.o.inputGeneration()
			if gen1 == gen0 {
				t.Fatal("generation unchanged at the guard's start")
			}
			g.enter(t, r.loop)
			close(g.proceed)
			r.loop.waitQueued(t, 1)
			gen2 := r.o.inputGeneration()
			if gen2 == gen1 {
				t.Fatal("generation unchanged at the last release")
			}
			if err := g.wait(t, r.loop); err != nil {
				t.Fatal(err)
			}
			if gen3 := r.o.inputGeneration(); gen3 == gen2 {
				t.Fatal("generation unchanged at the restoration")
			}
			if !r.o.inputAllowed() {
				t.Fatal("input still refused after the guard")
			}
		})
	}
}

func TestRegisterRefusesAPassiveSurfaceThatTakesInput(t *testing.T) {
	r := newRig(t)
	s := r.surface()
	s.passErr = errFake
	if _, err := r.o.register(rolePassive, s); !errors.Is(err, errFake) {
		t.Fatalf("err = %v", err)
	}
	if len(r.o.surfaces) != 0 {
		t.Fatal("refused surface was registered")
	}
	if _, err := r.o.register(rolePassive, nil); err == nil {
		t.Fatal("nil surface registered")
	}
}

func TestRegisterConfirmsHiddenAndExcludes(t *testing.T) {
	r := newRig(t)
	s := r.surface()
	ref, err := r.o.register(roleInteractive, s)
	if err != nil {
		t.Fatal(err)
	}
	if e, _ := r.plat.counts(); e != 1 || !slices.Contains(s.log, "visible false") || s.visible {
		t.Fatalf("excludes %d log %v: want exclusion and a confirmed hide", e, s.log)
	}
	if err := ref.unregister(); err != nil {
		t.Fatal(err)
	}
	if err := ref.setIntended(true); !errors.Is(err, errSurfaceGone) {
		t.Fatalf("setIntended after unregister: %v", err)
	}
	if len(r.o.surfaces) != 0 {
		t.Fatal("unregister left the surface")
	}
}

func TestEveryAcquisitionRechecksExclusion(t *testing.T) {
	r := newRig(t)
	s, _ := r.shown(t, roleInteractive)
	for range 2 {
		before, _ := r.plat.counts()
		g := r.held(t, context.Background(), guardCapture, nil)
		if err := g.finish(t, r.loop); err != nil {
			t.Fatal(err)
		}
		if after, _ := r.plat.counts(); after <= before {
			t.Fatal("exclusion not checked again")
		}
	}
	// Exclusion that starts failing later falls back to hiding.
	r.plat.failExcluding(s.h, errFake)
	g := r.held(t, context.Background(), guardCapture, nil)
	if s.visible {
		t.Fatal("stale exclusion trusted")
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
}

func TestNestedCaptureReportsLateCancellation(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	outer := r.held(t, context.Background(), guardCapture, nil)
	ctx, cancel := context.WithCancel(context.Background())
	inner := startGuard(r.o, ctx, guardCapture, nil)
	inner.enter(t, r.loop)
	cancel()
	close(inner.proceed)
	// The inner caller is not the last, so nothing waits on a restoration: the cancellation
	// found after its capture is still reported.
	if err := recvErr(t, inner.result); !errors.Is(err, context.Canceled) {
		t.Fatalf("inner err = %v, want the cancellation", err)
	}
	if err := outer.finish(t, r.loop); err != nil {
		t.Fatalf("outer err = %v", err)
	}
}

func TestNestedPointerKeepsSuccessAfterLateCancellation(t *testing.T) {
	r := newRig(t)
	r.shown(t, roleInteractive)
	outer := r.held(t, context.Background(), guardPointer, nil)
	ctx, cancel := context.WithCancel(context.Background())
	inner := startGuard(r.o, ctx, guardPointer, nil)
	inner.enter(t, r.loop)
	cancel()
	close(inner.proceed)
	if err := recvErr(t, inner.result); err != nil {
		t.Fatalf("inner err = %v, want the delivered success", err)
	}
	if err := outer.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
}

func TestCloseAfterACaptureIsReported(t *testing.T) {
	for _, k := range []guardKind{guardCapture, guardPointer} {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			r.shown(t, roleInteractive)
			g := r.held(t, context.Background(), k, nil)
			if err := r.o.close(); err != nil {
				t.Fatal(err)
			}
			close(g.proceed)
			err := recvErr(t, g.result)
			if k == guardCapture && !errors.Is(err, errOverlayClosed) {
				t.Fatalf("capture err = %v, want closed", err)
			}
			if k == guardPointer && err != nil {
				t.Fatalf("pointer err = %v, want the delivered success", err)
			}
		})
	}
}

func TestLostExclusionAtRecheckHidesEverything(t *testing.T) {
	r := newRig(t)
	a, _ := r.shown(t, roleInteractive)
	b, _ := r.shown(t, rolePassive)
	gate := make(chan struct{})
	r.plat.setGate(gate)
	g := startGuard(r.o, context.Background(), guardCapture, nil)
	r.loop.waitQueued(t, 1)
	r.loop.pump()
	if !a.visible || !b.visible {
		t.Fatal("excluded surfaces hidden")
	}
	r.plat.failExcluding(b.h, errFake) // only b loses its exclusion
	send(t, gate)
	r.loop.waitQueued(t, 1)
	r.loop.pump()
	if a.visible || b.visible {
		t.Fatalf("a %v b %v: a lost exclusion must hide every surface", a.visible, b.visible)
	}
	send(t, gate)
	r.plat.setGate(nil)
	g.enter(t, r.loop)
	if _, f := r.plat.counts(); f != 2 {
		t.Fatalf("flushes = %d, want a second flush after hiding", f)
	}
	r.plat.failExcluding(b.h, nil)
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !a.visible || !b.visible {
		t.Fatal("not restored")
	}
}
