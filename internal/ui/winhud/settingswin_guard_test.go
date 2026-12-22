package winhud

import (
	"context"
	"testing"
)

// settingsFake is the settings window as the overlay sees it: it can only hide.
func settingsFake(t *testing.T, r *testRig) (*fakeSurface, *surfaceRef) {
	t.Helper()
	s := r.surface()
	s.passErr = errWindowTakesInput
	ref, err := r.o.register(roleWindow, s)
	if err != nil {
		t.Fatal(err)
	}
	return s, ref
}

func TestSettingsWindowLeavesEveryPointerGuard(t *testing.T) {
	r := newRig(t)
	win, ref := settingsFake(t, r)
	if err := ref.setIntended(true); err != nil {
		t.Fatal(err)
	}
	g := r.held(t, context.Background(), guardPointer, nil)
	if win.visible || !r.o.pointerHeld() {
		t.Fatalf("visible %v, pointer held %v: want hidden under the guard", win.visible, r.o.pointerHeld())
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
	if !win.visible || r.o.pointerHeld() {
		t.Fatal("the window did not come back")
	}
}

func TestSettingsWindowStaysUpForAnExcludedCapture(t *testing.T) {
	r := newRig(t)
	win, ref := settingsFake(t, r)
	if err := ref.setIntended(true); err != nil {
		t.Fatal(err)
	}
	g := r.held(t, context.Background(), guardCapture, nil)
	if !win.visible || r.o.pointerHeld() {
		t.Fatal("an excluded window left a capture, or counted as a pointer guard")
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}

	r.plat.failExcluding(win.h, errFake)
	g = r.held(t, context.Background(), guardCapture, nil)
	if win.visible {
		t.Fatal("a window that cannot be excluded stayed up during a capture")
	}
	if err := g.finish(t, r.loop); err != nil {
		t.Fatal(err)
	}
}

func TestSettingsWindowOpenedUnderAGuardWaits(t *testing.T) {
	for k := range guardKinds {
		t.Run(k.String(), func(t *testing.T) {
			r := newRig(t)
			g := r.held(t, context.Background(), k, nil)
			win, ref := settingsFake(t, r)
			if err := ref.setIntended(true); err != nil {
				t.Fatal(err)
			}
			if win.visible {
				t.Fatal("the window showed during a guard")
			}
			if err := g.finish(t, r.loop); err != nil {
				t.Fatal(err)
			}
			if !win.visible {
				t.Fatal("the window did not show after the guard")
			}
		})
	}
}

func TestPointerGuardFailsClosedWhenTheSettingsWindowStays(t *testing.T) {
	r := newRig(t)
	win, ref := settingsFake(t, r)
	if err := ref.setIntended(true); err != nil {
		t.Fatal(err)
	}
	win.visErr = errFake
	g := startGuard(r.o, context.Background(), guardPointer, nil)
	r.loop.waitQueued(t, 1)
	err := g.finish(t, r.loop)
	if err == nil || g.ran.Load() {
		t.Fatalf("err %v, ran %v: want a refused guard", err, g.ran.Load())
	}
}
