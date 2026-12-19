package scene

import (
	"math"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// Shared shape metrics, in logical pixels. The renderer draws with these same values so clipping
// decisions here and strokes there never disagree.
const (
	// StrokePad is how far a stroke or glow may bleed past its geometry. A shape whose padded
	// bounds overlap an output is drawn on that output, so a ring ending on a seam is not cut on
	// one side.
	StrokePad = 8
	// ArrowHeadLen is the length of an arrow's barbs; short arrows scale it down to 40% of the shaft.
	ArrowHeadLen = 12.0
	// ArrowHeadAngle is the angle between each barb and the shaft, in radians.
	ArrowHeadAngle = 28 * math.Pi / 180
)

var headCos, headSin = math.Cos(ArrowHeadAngle), math.Sin(ArrowHeadAngle)

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func rectFinite(r desktop.Rect) bool {
	return finite(r.X) && finite(r.Y) && finite(r.W) && finite(r.H) &&
		finite(r.X+r.W) && finite(r.Y+r.H)
}

func inflate(r desktop.Rect, d float64) desktop.Rect {
	return desktop.Rect{X: r.X - d, Y: r.Y - d, W: r.W + 2*d, H: r.H + 2*d}
}

// overlaps reports whether a and b share area; rectangles that only touch do not overlap.
func overlaps(a, b desktop.Rect) bool {
	return a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H
}

// circleTouches reports whether the disc (c, r) shares area with rect.
func circleTouches(rect desktop.Rect, c desktop.Point, r float64) bool {
	if r <= 0 {
		return false
	}
	nx := math.Min(math.Max(c.X, rect.X), rect.X+rect.W)
	ny := math.Min(math.Max(c.Y, rect.Y), rect.Y+rect.H)
	dx, dy := c.X-nx, c.Y-ny
	return dx*dx+dy*dy < r*r
}

// segmentHits reports whether the segment a→b touches the closed rectangle r (Liang–Barsky).
func segmentHits(r desktop.Rect, a, b desktop.Point) bool {
	t0, t1 := 0.0, 1.0
	dx, dy := b.X-a.X, b.Y-a.Y
	clip := func(p, q float64) bool {
		if p == 0 {
			return q >= 0
		}
		t := q / p
		if p < 0 {
			if t > t1 {
				return false
			}
			t0 = math.Max(t0, t)
		} else {
			if t < t0 {
				return false
			}
			t1 = math.Min(t1, t)
		}
		return true
	}
	return clip(-dx, a.X-r.X) && clip(dx, r.X+r.W-a.X) &&
		clip(-dy, a.Y-r.Y) && clip(dy, r.Y+r.H-a.Y)
}

// arrowHead returns the two barb tips of an arrow from→to. ok is false only when the arrow has no
// direction (from == to, or a non-finite length); any shorter-than-a-barb shaft still draws, with
// proportionally smaller barbs.
func arrowHead(from, to desktop.Point) (l, r desktop.Point, ok bool) {
	dx, dy := to.X-from.X, to.Y-from.Y
	n := math.Hypot(dx, dy)
	if !finite(n) || n == 0 {
		return desktop.Point{}, desktop.Point{}, false
	}
	h := math.Min(ArrowHeadLen, 0.4*n)
	// Reversed unit direction scaled to the barb length, rotated by ±ArrowHeadAngle.
	bx, by := -dx/n*h, -dy/n*h
	l = desktop.Point{X: to.X + bx*headCos - by*headSin, Y: to.Y + bx*headSin + by*headCos}
	r = desktop.Point{X: to.X + bx*headCos + by*headSin, Y: to.Y - bx*headSin + by*headCos}
	return l, r, true
}
