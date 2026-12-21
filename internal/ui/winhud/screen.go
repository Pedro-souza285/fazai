package winhud

import (
	"errors"
	"fmt"
	"math"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// screen is one monitor as the loop sees it: the display it hands the overlay and the work
// area, in device pixels, the capsule hangs in.
type screen struct {
	d    display
	work pxRect
}

var errNoScreen = errors.New("winhud: no monitor to show the HUD on")

// hudScreen is the monitor the capsule hangs on: the primary one, which Windows places at the
// desktop origin, or the first listed when none holds the origin.
func hudScreen(ss []screen) (screen, error) {
	if len(ss) == 0 {
		return screen{}, errNoScreen
	}
	for _, s := range ss {
		r := s.d.Dev
		if r.x0 <= 0 && 0 < r.x1 && r.y0 <= 0 && 0 < r.y1 {
			return s, nil
		}
	}
	return ss[0], nil
}

// displaysOf is the overlay's view of the monitors.
func displaysOf(ss []screen) []display {
	ds := make([]display, len(ss))
	for i, s := range ss {
		ds[i] = s.d
	}
	return ds
}

// devRect is an output's layout rectangle in device pixels. On Windows the layout is physical
// pixels (the process is per-monitor DPI aware), so every edge must be a whole number that fits
// a LONG; anything else is refused rather than rounded.
func devRect(r desktop.Rect) (pxRect, error) {
	edges := [4]float64{r.X, r.Y, r.X + r.W, r.Y + r.H}
	var v [4]int
	for i, e := range edges {
		if math.IsNaN(e) || math.IsInf(e, 0) || e != math.Trunc(e) || e < math.MinInt32 || e > math.MaxInt32 {
			return pxRect{}, fmt.Errorf("winhud: monitor edge %v is not a device pixel", e)
		}
		v[i] = int(e)
	}
	p := pxRect{v[0], v[1], v[2], v[3]}
	if p.empty() {
		return pxRect{}, fmt.Errorf("winhud: monitor %v is empty", r)
	}
	return p, nil
}
