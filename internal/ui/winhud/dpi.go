package winhud

import (
	"fmt"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/hud/layout"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// DPI range Windows reports for a monitor: 100% to 800% scaling.
const (
	baseDPI = 96
	minDPI  = baseDPI
	maxDPI  = 8 * baseDPI
)

// scale maps logical pixels to a monitor's device pixels at its DPI. The mapping is exact
// integer arithmetic, dev(x) = floor(x * dpi / 96), so neighbouring logical rectangles never
// share or skip a device pixel at fractional scales, and logical is its exact inverse.
type scale struct{ dpi int }

func newScale(dpi int) (scale, error) {
	if dpi < minDPI || dpi > maxDPI {
		return scale{}, fmt.Errorf("winhud: monitor DPI %d outside %d..%d", dpi, minDPI, maxDPI)
	}
	return scale{dpi: dpi}, nil
}

// floorDiv is a/b rounded toward negative infinity, for b > 0.
func floorDiv(a, b int64) int64 {
	q := a / b
	if a%b != 0 && a < 0 {
		q--
	}
	return q
}

// dev is the device pixel where logical coordinate x begins.
func (s scale) dev(x int) int { return int(floorDiv(int64(x)*int64(s.dpi), baseDPI)) }

// devf is a logical length in fractional device pixels, for radii and stroke widths.
func (s scale) devf(x int) float64 { return float64(x) * float64(s.dpi) / baseDPI }

// logical is the logical pixel holding device pixel d: the largest x with dev(x) <= d.
func (s scale) logical(d int) int {
	return int(floorDiv(int64(d)*baseDPI+baseDPI-1, int64(s.dpi)))
}

// rect is a logical rectangle's device pixels.
func (s scale) rect(r layout.Rect) pxRect {
	return pxRect{s.dev(r.X), s.dev(r.Y), s.dev(r.X + r.W), s.dev(r.Y + r.H)}
}

// boundsIn is the logical room a capsule has in a monitor work area given in device pixels:
// its width, and its height less the HUD margins at both edges, so the capsule never reaches
// the far edge whichever edge it hangs from. A work area too small for the margins is 1, not 0,
// which would mean "unknown" and lift every bound.
func (s scale) boundsIn(work pxRect) Bounds {
	w := s.logicalLen(work.w())
	h := s.logicalLen(work.h()) - style.HUDMarginTop - style.HUDMarginBottom
	return Bounds{W: max(1, w), H: max(1, h)}
}

// logicalLen is the longest logical length whose device length fits in n device pixels.
func (s scale) logicalLen(n int) int { return int(floorDiv(int64(n)*baseDPI, int64(s.dpi))) }

// place is the device origin of a w×h capsule in a monitor work area: centred, at the HUD
// margin from the top or, when edge is HUDBottom, from the bottom. Origins are signed, as
// monitors left of or above the primary have negative coordinates. A capsule larger than the
// work area keeps its top-left corner inside it.
func (s scale) place(work pxRect, w, h int, edge core.HUDEdge) (x, y int) {
	x = work.x0 + (work.w()-w)/2
	y = work.y0 + s.dev(style.HUDMarginTop)
	if edge == core.HUDBottom {
		y = work.y1 - h - s.dev(style.HUDMarginBottom)
	}
	return max(x, work.x0), max(y, work.y0)
}
