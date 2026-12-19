package hud

import (
	"context"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"

	coreglib "github.com/diamondburned/gotk4/pkg/core/glib"
	"github.com/diamondburned/gotk4/pkg/gdk/v4"
	"github.com/diamondburned/gotk4/pkg/gio/v2"
	"github.com/diamondburned/gotk4/pkg/glib/v2"
	"github.com/diamondburned/gotk4/pkg/gtk/v4"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/capture"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/hudmodel"
	"github.com/nathabonfim59/fazai/internal/ui/style"
	"github.com/nathabonfim59/fazai/internal/ui/uitest"
)

// settleBudget bounds one wait for the capsule to come to rest.
const settleBudget = 5 * time.Second

// TestLiveWidgets builds the real HUD on the private headless compositor, as the host
// does, and drives its scene engine (apply, then resize, present and the frame tick) on
// the live output. Sizes and positions are read back from GTK once the capsule is at
// rest. GTK is single-threaded, so every check runs in this one test on one locked OS
// thread.
//
// Run on Boat inside the private sway of internal/ui/testdata/live-capture.sh
// (FAZAI_LIVE_UI=1, FAZAI_LIVE_PRIVATE=1); it never opens a window on the user's session.
func TestLiveWidgets(t *testing.T) {
	uitest.Live(t)
	uitest.RequirePrivateWayland(t)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if !gtk.InitCheck() {
		t.Fatal("gtk could not open the private display")
	}
	display := gdk.DisplayGetDefault()
	css := gtk.NewCSSProvider()
	css.LoadFromString(style.HUDCSS())
	gtk.StyleContextAddProviderForDisplay(display, css, gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)
	defer gtk.StyleContextRemoveProviderForDisplay(display, css)

	app := gtk.NewApplication("dev.fazai.HUDLiveTest", gio.ApplicationNonUnique)
	if err := app.Register(context.Background()); err != nil {
		t.Fatalf("register the GTK application: %v", err)
	}
	coord, err := capture.New(func(fn func()) { coreglib.IdleAdd(fn) }, func() { display.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	defer coord.Close()
	model := hudmodel.New(core.Status{State: core.StateIdle, Settings: core.DefaultSettings()}, nil, nil)
	h, err := New(app, coord, model, "top")
	if err != nil {
		t.Fatalf("hud.New: %v", err)
	}
	defer h.Close()

	l := &liveHUD{t: t, h: h}
	l.checkFixedHeights()
	l.checkOverflow()
	l.checkCloseRail()
}

type liveHUD struct {
	t *testing.T
	h *HUD
}

// show hands s to the HUD's scene engine and waits for the capsule to come to rest.
// onFrame, if set, runs on every frame until then.
func (l *liveHUD) show(s layout.Scene, onFrame func()) {
	l.t.Helper()
	l.h.apply(s)
	l.settle(onFrame)
}

// settle iterates the main loop until the window is mapped, the pose has settled and
// layoutLag+1 frames have been laid out since, so the allocation is the settled one.
func (l *liveHUD) settle(onFrame func()) {
	l.t.Helper()
	rest := 0
	id := l.h.w.capsule.AddTickCallback(func(gtk.Widgetter, gdk.FrameClocker) bool {
		if onFrame != nil {
			onFrame()
		}
		if l.h.w.win.Visible() && l.h.pose.Settled() {
			rest++
		} else {
			rest = 0
		}
		return true
	})
	defer l.h.w.capsule.RemoveTickCallback(id)
	// A blocking iteration needs a source that is sure to fire if frames stop.
	wake := coreglib.TimeoutAdd(50, func() bool { return true })
	defer coreglib.SourceRemove(wake)
	ctx := glib.MainContextDefault()
	deadline := time.Now().Add(settleBudget)
	for rest <= layoutLag {
		if time.Now().After(deadline) {
			l.t.Fatalf("capsule not at rest within %v (mapped %v, settled %v)", settleBudget,
				l.h.w.win.Visible(), l.h.pose.Settled())
		}
		ctx.Iteration(true)
	}
}

// height is the capsule's laid-out height, hairline included: what the captures measure.
func (l *liveHUD) height() int {
	l.t.Helper()
	b, ok := l.h.w.capsule.ComputeBounds(l.h.w.win)
	if !ok {
		l.t.Fatal("capsule has no bounds in its window")
	}
	return int(math.Round(float64(b.Height())))
}

func (l *liveHUD) outputH() int {
	_, oh := l.h.output()
	if oh <= 0 {
		l.t.Fatal("the HUD is not on an output")
	}
	return oh
}

func vPolicy(w *widgets) gtk.PolicyType {
	_, v := w.clip.Policy()
	return v
}

// Island and banner have exact heights: the capsule's minimum must fit inside them, or
// GTK allocates the minimum instead. B-M1 captured the listening banner at 48: the clip's
// automatic vertical scrollbar demanded its own minimum height.
func (l *liveHUD) checkFixedHeights() {
	for _, c := range []struct {
		name  string
		scene layout.Scene
	}{
		{"island", layout.Scene{Shape: layout.Island, StateClass: "fazai-thinking", Label: "Thinking"}},
		{"listening banner", layout.Scene{Shape: layout.Banner, StateClass: "fazai-listening",
			Stable: "open the fazai repo on github", Tentative: "and"}},
		{"step banner", layout.Scene{Shape: layout.Banner, StateClass: "fazai-acting",
			Label: "Opening the browser", Count: "Step 2"}},
	} {
		l.show(c.scene, nil)
		want := layout.Height(c.scene.Shape, 0, 0)
		if got := l.height(); got != want {
			l.t.Errorf("%s: capsule is %d high, want %d", c.name, got, want)
		}
		if minH, _, _, _ := l.h.w.capsule.Measure(gtk.OrientationVertical, l.h.sizeW); minH > want {
			l.t.Errorf("%s: capsule minimum height %d exceeds its fixed height %d", c.name, minH, want)
		}
	}
}

// A panel taller than the output allows is capped, gets its scrollbar once it has stopped
// moving, and scrolls. The next banner drops the scrollbar before it starts to shrink, so
// the scrollbar's minimum never holds the morph or the banner open.
func (l *liveHUD) checkOverflow() {
	long := strings.Repeat("The request failed and the error goes on for many lines. ", 120)
	panel := layout.Scene{Shape: layout.Panel, StateClass: "fazai-error", Label: "Error", Close: true, Error: long}
	scrollbarMoving := false
	l.show(panel, func() {
		if !l.h.pose.Settled() && vPolicy(l.h.w) != gtk.PolicyExternal {
			scrollbarMoving = true
		}
	})
	if scrollbarMoving {
		l.t.Error("overflowing panel: the scrollbar came while the capsule was still moving")
	}
	capped := layout.Height(layout.Panel, math.MaxInt32/2, l.outputH())
	if got := l.height(); got != capped {
		l.t.Errorf("overflowing panel: capsule is %d high, want the output cap %d", got, capped)
	}
	if v := vPolicy(l.h.w); v != gtk.PolicyAutomatic {
		l.t.Errorf("overflowing panel at rest: vertical scrollbar policy %v, want automatic", v)
	}
	if !gtk.BaseWidget(l.h.w.clip.VScrollbar()).ChildVisible() {
		l.t.Error("overflowing panel at rest: the scrollbar is not shown")
	}
	adj := l.h.w.clip.VAdjustment()
	if adj.Upper() <= adj.PageSize() {
		l.t.Fatalf("overflowing panel: content %.0f fits the page %.0f", adj.Upper(), adj.PageSize())
	}
	adj.SetValue(adj.Upper())
	l.settle(nil)
	if adj.Value() <= 0 {
		l.t.Error("overflowing panel does not scroll")
	}

	banner := layout.Scene{Shape: layout.Banner, StateClass: "fazai-listening", Stable: "open the fazai repo"}
	l.h.apply(banner)
	if v := vPolicy(l.h.w); v != gtk.PolicyExternal {
		l.t.Errorf("banner after an overflowing panel: vertical scrollbar policy %v as the morph starts, want external", v)
	}
	l.settle(nil)
	if got := l.height(); got != style.BannerH {
		l.t.Errorf("banner after an overflowing panel: capsule is %d high, want %d", got, style.BannerH)
	}
}

// The close button sits at the header's right end whether or not a label fills the
// header: the entry (no label) must put it where the result does, never beside the
// lead mark.
func (l *liveHUD) checkCloseRail() {
	right := map[string]float32{}
	for _, c := range []struct {
		name  string
		scene layout.Scene
	}{
		{"result", layout.Scene{Shape: layout.Panel, StateClass: "fazai-done", Label: "Done", Count: "5 steps",
			Close: true, Reply: "Done.", ReplyFinal: true}},
		{"entry", layout.Scene{Shape: layout.Panel, Close: true, Entry: true, Keyboard: layout.KeyboardOnDemand}},
	} {
		l.show(c.scene, nil)
		b, ok := l.h.w.close.ComputeBounds(l.h.w.capsule)
		if !ok {
			l.t.Fatalf("%s: close button has no bounds in the capsule", c.name)
		}
		right[c.name] = b.X() + b.Width()
		f, ok := l.h.w.field.ComputeBounds(l.h.w.capsule)
		if !ok {
			l.t.Fatalf("%s: lead mark has no bounds in the capsule", c.name)
		}
		// Anything less than half the capsule between them is hugging the mark.
		if gap := b.X() - (f.X() + f.Width()); gap < float32(l.h.sizeW)/2 {
			l.t.Errorf("%s: close button is %.0f px from the lead mark", c.name, gap)
		}
	}
	if d := right["entry"] - right["result"]; d < -0.5 || d > 0.5 {
		l.t.Errorf("entry close right edge %.1f, result %.1f: want the same rail", right["entry"], right["result"])
	}
}
