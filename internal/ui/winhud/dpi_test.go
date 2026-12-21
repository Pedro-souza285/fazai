package winhud

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// testDPIs are 100%, 125%, 150%, 175% and 200% scaling.
var testDPIs = []int{96, 120, 144, 168, 192}

func mustScale(t testing.TB, dpi int) scale {
	t.Helper()
	sc, err := newScale(dpi)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func TestScaleRange(t *testing.T) {
	for _, dpi := range []int{0, -96, 72, 95, 769, 1 << 20} {
		if _, err := newScale(dpi); err == nil {
			t.Errorf("DPI %d accepted", dpi)
		}
	}
	for _, dpi := range []int{96, 120, 144, 192, 288, 768} {
		if _, err := newScale(dpi); err != nil {
			t.Errorf("DPI %d: %v", dpi, err)
		}
	}
}

// logical is the exact inverse of dev, negatives included: device pixel d belongs to the
// logical pixel whose span [dev(x), dev(x+1)) holds it.
func TestLogicalInvertsDev(t *testing.T) {
	for _, dpi := range append(testDPIs, 216, 240, 288, 768) {
		sc := mustScale(t, dpi)
		for x := -300; x <= 300; x++ {
			lo, hi := sc.dev(x), sc.dev(x+1)
			if hi <= lo {
				t.Fatalf("dpi %d: logical %d spans no device pixel [%d, %d)", dpi, x, lo, hi)
			}
			for d := lo; d < hi; d++ {
				if got := sc.logical(d); got != x {
					t.Fatalf("dpi %d: logical(%d) = %d, want %d", dpi, d, got, x)
				}
			}
		}
	}
}

// At fractional scales a button's first and last device pixels hit it and the pixels just
// outside miss it, so hover and click match what is drawn.
func TestFractionalButtonEdgesHit(t *testing.T) {
	v := fullView(core.StateWaiting)
	for _, dpi := range testDPIs {
		sc := mustScale(t, dpi)
		f := compose(v, &mono{}, Bounds{W: 1920, H: 1000})
		if len(f.Buttons) < 2 {
			t.Fatalf("dpi %d: want Deny and Allow, got %d buttons", dpi, len(f.Buttons))
		}
		for _, b := range f.Buttons {
			r := sc.rect(b.Box)
			cy := sc.logical((r.y0 + r.y1) / 2)
			for _, tc := range []struct {
				d   int
				hit bool
			}{{r.x0, true}, {r.x1 - 1, true}, {r.x0 - 1, false}, {r.x1, false}} {
				got, ok := f.Hit(sc.logical(tc.d), cy)
				if ok != tc.hit || (ok && got != b.Target) {
					t.Errorf("dpi %d %v: device x %d (button %d..%d) hit %v %v, want %v",
						dpi, b.Target.Action, tc.d, r.x0, r.x1, got, ok, tc.hit)
				}
			}
		}
	}
}

func TestBoundsLessMargins(t *testing.T) {
	for _, tc := range []struct {
		dpi  int
		work pxRect
		want Bounds
	}{
		{96, pxRect{0, 0, 800, 600}, Bounds{W: 800, H: 600 - style.HUDMarginTop - style.HUDMarginBottom}},
		{144, pxRect{-2560, -100, 0, 1340}, Bounds{W: 1706, H: 960 - style.HUDMarginTop - style.HUDMarginBottom}},
		{192, pxRect{0, 0, 3840, 2088}, Bounds{W: 1920, H: 1044 - style.HUDMarginTop - style.HUDMarginBottom}},
		{96, pxRect{0, 0, 30, 20}, Bounds{W: 30, H: 1}}, // smaller than the margins: still bounded
	} {
		sc := mustScale(t, tc.dpi)
		got := sc.boundsIn(tc.work)
		if got != tc.want {
			t.Errorf("dpi %d work %v: %+v, want %+v", tc.dpi, tc.work, got, tc.want)
		}
		if sc.dev(got.W) > tc.work.w() {
			t.Errorf("dpi %d: logical width %d is %d device pixels, past %d", tc.dpi, got.W, sc.dev(got.W), tc.work.w())
		}
	}
}

func TestPlaceSignedOrigins(t *testing.T) {
	sc := mustScale(t, 144)
	left := pxRect{-2560, -200, 0, 1240} // a monitor left of and above the primary
	x, y := sc.place(left, 600, 90, "top")
	if x != -2560+(2560-600)/2 || y != -200+sc.dev(style.HUDMarginTop) {
		t.Errorf("top on a negative monitor: (%d, %d)", x, y)
	}
	x, y = sc.place(left, 600, 90, "bottom")
	if x != -1580 || y != 1240-90-sc.dev(style.HUDMarginBottom) {
		t.Errorf("bottom on a negative monitor: (%d, %d)", x, y)
	}
	// Larger than the work area: the top-left corner stays on the monitor.
	x, y = sc.place(left, 4000, 3000, "bottom")
	if x != left.x0 || y != left.y0 {
		t.Errorf("oversized: (%d, %d), want the work area's corner", x, y)
	}
}

// A composed frame laid out in a work area's bounds fits it in device pixels with the margins.
func TestFrameFitsWorkArea(t *testing.T) {
	for _, dpi := range testDPIs {
		sc := mustScale(t, dpi)
		for _, work := range []pxRect{{0, 0, 800, 600}, {0, 0, 1920, 1040}, {-1280, 0, 0, 984}} {
			b := sc.boundsIn(work)
			for _, st := range allStates {
				f := compose(fullView(st), &mono{}, b)
				if f.Empty() {
					continue
				}
				w, h := sc.dev(f.W), sc.dev(f.H)
				if w > work.w() || h+sc.dev(style.HUDMarginTop)+sc.dev(style.HUDMarginBottom) > work.h() {
					t.Errorf("dpi %d %v %v: %d×%d does not fit", dpi, work, st, w, h)
				}
				x, y := sc.place(work, w, h, "top")
				if (pxRect{x, y, x + w, y + h}).intersect(work) != (pxRect{x, y, x + w, y + h}) {
					t.Errorf("dpi %d %v %v: placed at (%d, %d) outside", dpi, work, st, x, y)
				}
			}
		}
	}
}
