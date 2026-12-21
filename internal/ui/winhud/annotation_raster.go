package winhud

import (
	"math"

	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/ui/scene"
)

// maxSpans is the most x ranges one row of a stroke footprint has: an arrow's three segments.
const maxSpans = 3

// spanBuf holds one row's x ranges. It is returned by value so it stays on the stack.
type spanBuf [maxSpans + 1][2]float64

// centreLine is a stroke's path in device pixels: the unsigned distance from a point to it, its
// extent, and per row the x ranges outside which no point is within reach of it. Strokes visit
// only those ranges, so their cost follows the stroke's footprint rather than its bounding box,
// and they are generic over the path so painting needs no closure or interface allocation.
type centreLine interface {
	dist(x, y float64) float64
	extent() (x0, y0, x1, y1 float64)
	spans(y, reach float64) (spanBuf, int)
}

// strokeShape draws every pixel whose centre lies within lw/2 of s's path, antialiased over one
// pixel, clipped to c. Overlapping ranges of a row are merged so no pixel is composited twice.
func strokeShape[S centreLine](c *canvas, s S, lw float64, p premul) {
	x0, y0, x1, y1 := s.extent()
	clip := boxAround(x0, y0, x1, y1, lw).intersect(c.bounds())
	if clip.empty() {
		return
	}
	half := lw/2 + 0.5
	var px [maxSpans + 1][2]int
	for y := clip.y0; y < clip.y1; y++ {
		fy := float64(y) + 0.5
		sp, n := s.spans(fy, half)
		// Pixel ranges whose centres may fall in a span, clipped and sorted by start.
		m := 0
		for k := range n {
			a := max(clip.x0, clampInt(math.Floor(sp[k][0]-0.5)))
			b := min(clip.x1, clampInt(math.Ceil(sp[k][1]-0.5))+1)
			if a >= b {
				continue
			}
			j := m
			for ; j > 0 && px[j-1][0] > a; j-- {
				px[j] = px[j-1]
			}
			px[j] = [2]int{a, b}
			m++
		}
		row := y * c.w * 4
		end := clip.x0
		for k := range m {
			a, b := max(px[k][0], end), px[k][1]
			for x := a; x < b; x++ {
				c.over(row+x*4, p, coverage(half-s.dist(float64(x)+0.5, fy)))
			}
			end = max(end, b)
		}
	}
}

// clampInt converts a pixel coordinate already rounded to a whole number, clamping it far past
// any canvas first so the conversion cannot overflow; NaN becomes 0.
func clampInt(v float64) int {
	const lim = maxSide + 2
	if !(v > -lim) {
		if math.IsNaN(v) {
			return 0
		}
		return -lim
	}
	return int(math.Min(v, lim))
}

// boxAround is the device pixels a stroke lw wide along a path spanning (x0, y0)–(x1, y1) can
// touch, clamped so the conversion cannot overflow.
func boxAround(x0, y0, x1, y1, lw float64) pxRect {
	d := lw/2 + 1
	return pxRect{clampInt(math.Floor(x0 - d)), clampInt(math.Floor(y0 - d)), clampInt(math.Ceil(x1 + d)), clampInt(math.Ceil(y1 + d))}
}

// ellipseLine is the ellipse inscribed in a rectangle, or a circle when rx == ry.
type ellipseLine struct{ cx, cy, rx, ry float64 }

func ellipseOf(r desktop.Rect, dx, dy float64) ellipseLine {
	return ellipseLine{r.X + r.W/2 - dx, r.Y + r.H/2 - dy, r.W / 2, r.H / 2}
}

func (e ellipseLine) extent() (x0, y0, x1, y1 float64) {
	return e.cx - e.rx, e.cy - e.ry, e.cx + e.rx, e.cy + e.ry
}

// dist is the first-order distance to the ellipse: its implicit function over its gradient,
// exact on a circle and close near the stroke of any ellipse.
func (e ellipseLine) dist(x, y float64) float64 {
	if !(e.rx > 0) || !(e.ry > 0) {
		return math.Inf(1)
	}
	u, v := (x-e.cx)/e.rx, (y-e.cy)/e.ry
	q := math.Hypot(u, v)
	g := math.Hypot(u/e.rx, v/e.ry)
	if g == 0 {
		return math.Min(e.rx, e.ry)
	}
	return math.Abs(q-1) * q / g
}

// spans bounds dist <= reach between two scaled copies of the ellipse: since the gradient is at
// most q/min(rx, ry), dist >= |q-1|·min(rx, ry), so points with |q-1| > reach/min(rx, ry) are
// out of reach.
func (e ellipseLine) spans(y, reach float64) (sp spanBuf, n int) {
	m := math.Min(e.rx, e.ry)
	if !(m > 0) {
		return sp, 0
	}
	so, si := 1+reach/m, 1-reach/m
	wo, ok := halfWidth(e.rx*so, e.ry*so, y-e.cy)
	if !ok {
		return sp, 0
	}
	if si > 0 {
		if wi, in := halfWidth(e.rx*si, e.ry*si, y-e.cy); in && wi > 0 {
			sp[0] = [2]float64{e.cx - wo, e.cx - wi}
			sp[1] = [2]float64{e.cx + wi, e.cx + wo}
			return sp, 2
		}
	}
	sp[0] = [2]float64{e.cx - wo, e.cx + wo}
	return sp, 1
}

// halfWidth is the half width of the ellipse with semi-axes a, b at height dy from its centre.
func halfWidth(a, b, dy float64) (float64, bool) {
	t := dy / b
	if !(math.Abs(t) <= 1) {
		return 0, false
	}
	return a * math.Sqrt(1-t*t), true
}

// roundRectLine is a rounded rectangle's outline.
type roundRectLine struct{ r roundRect }

func (l roundRectLine) extent() (x0, y0, x1, y1 float64) {
	return l.r.cx - l.r.hw, l.r.cy - l.r.hh, l.r.cx + l.r.hw, l.r.cy + l.r.hh
}

func (l roundRectLine) dist(x, y float64) float64 { return math.Abs(l.r.dist(x, y)) }

// spans: the outline lies outside the rectangle shrunk by the corner radius, so a row through
// that shrunk rectangle, shrunk again by reach, skips its middle.
func (l roundRectLine) spans(y, reach float64) (sp spanBuf, n int) {
	r := l.r
	dy := math.Abs(y - r.cy)
	if !(dy <= r.hh+reach) {
		return sp, 0
	}
	ox := r.hw + reach
	ix, iy := r.hw-r.rad-reach, r.hh-r.rad-reach
	if ix > 0 && dy < iy {
		sp[0] = [2]float64{r.cx - ox, r.cx - ix}
		sp[1] = [2]float64{r.cx + ix, r.cx + ox}
		return sp, 2
	}
	sp[0] = [2]float64{r.cx - ox, r.cx + ox}
	return sp, 1
}

// arrowLine is an arrow's shaft and both barbs, stroked as one path so the halo is laid once
// where they meet.
type arrowLine struct{ seg [maxSpans][4]float64 }

func arrowOf(it scene.Item, dx, dy float64) arrowLine {
	tx, ty := it.To.X-dx, it.To.Y-dy
	return arrowLine{[maxSpans][4]float64{
		{it.From.X - dx, it.From.Y - dy, tx, ty},
		{it.HeadL.X - dx, it.HeadL.Y - dy, tx, ty},
		{it.HeadR.X - dx, it.HeadR.Y - dy, tx, ty},
	}}
}

func (a arrowLine) extent() (x0, y0, x1, y1 float64) {
	x0, y0, x1, y1 = math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, s := range a.seg {
		x0, x1 = math.Min(x0, math.Min(s[0], s[2])), math.Max(x1, math.Max(s[0], s[2]))
		y0, y1 = math.Min(y0, math.Min(s[1], s[3])), math.Max(y1, math.Max(s[1], s[3]))
	}
	return x0, y0, x1, y1
}

func (a arrowLine) dist(x, y float64) float64 {
	d := math.Inf(1)
	for _, s := range a.seg {
		d = math.Min(d, segmentDist(x, y, s[0], s[1], s[2], s[3]))
	}
	return d
}

func (a arrowLine) spans(y, reach float64) (sp spanBuf, n int) {
	for _, s := range a.seg {
		if lo, hi, ok := segmentSpan(y, reach, s[0], s[1], s[2], s[3]); ok {
			sp[n] = [2]float64{lo, hi}
			n++
		}
	}
	return sp, n
}

// segmentDist is the distance from (x, y) to the segment (ax, ay)–(bx, by): round caps.
func segmentDist(x, y, ax, ay, bx, by float64) float64 {
	vx, vy := bx-ax, by-ay
	l2 := vx*vx + vy*vy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((x-ax)*vx+(y-ay)*vy)/l2))
	}
	return math.Hypot(x-ax-t*vx, y-ay-t*vy)
}

// segmentSpan is the x range of row y within reach of the segment: within reach of its line,
// whose horizontal reach is reach·length/|dy|, and within its x extent widened by reach.
func segmentSpan(y, reach, ax, ay, bx, by float64) (lo, hi float64, ok bool) {
	if y < math.Min(ay, by)-reach || y > math.Max(ay, by)+reach {
		return 0, 0, false
	}
	lo, hi = math.Min(ax, bx)-reach, math.Max(ax, bx)+reach
	vx, vy := bx-ax, by-ay
	if math.Abs(vy) > 1e-9 {
		xc := ax + (y-ay)*vx/vy
		hw := reach * math.Hypot(vx, vy) / math.Abs(vy)
		lo, hi = math.Max(lo, xc-hw), math.Min(hi, xc+hw)
	}
	return lo, hi, lo <= hi
}

// circleLine is a circle's outline, for pulse rings: an ellipse with equal radii, whose
// distance is exact.
func circleLine(cx, cy, r float64) ellipseLine { return ellipseLine{cx, cy, r, r} }

// fillDisc fills the disc of radius r at (cx, cy), antialiased, clipped to c. Discs are the
// small label anchor dots.
func (c *canvas) fillDisc(cx, cy, r float64, p premul) {
	if !(r > 0) {
		return
	}
	clip := boxAround(cx-r, cy-r, cx+r, cy+r, 0).intersect(c.bounds())
	for y := clip.y0; y < clip.y1; y++ {
		i := (y*c.w + clip.x0) * 4
		for x := clip.x0; x < clip.x1; x, i = x+1, i+4 {
			c.over(i, p, coverage(r+0.5-math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)))
		}
	}
}

// dim covers all of c, which must be clear, with p, then opens the holes (display device
// rectangles; c's top-left is display pixel (dx, dy)). Each hole visits only its own pixels:
// whole interior rows are cleared in bulk, and an edge pixel keeps the lower of what it holds
// and what p leaves with the hole's share of it opened, so overlapping holes union instead of
// flipping back to dim.
func (c *canvas) dim(holes []desktop.Rect, dx, dy float64, p premul) {
	if c.w == 0 || c.h == 0 {
		return
	}
	stride := c.w * 4
	for i := 0; i < stride; i += 4 {
		copy(c.pix[i:i+4], p[:])
	}
	for off := stride; off < len(c.pix); off += stride {
		copy(c.pix[off:off+stride], c.pix[:stride])
	}
	for _, h := range holes {
		x0, y0 := h.X-dx, h.Y-dy
		x1, y1 := x0+h.W, y0+h.H
		box := boxAround(x0, y0, x1, y1, 0).intersect(c.bounds())
		// Pixels wholly inside the hole.
		in := pxRect{clampInt(math.Ceil(x0)), clampInt(math.Ceil(y0)), clampInt(math.Floor(x1)), clampInt(math.Floor(y1))}.intersect(box)
		for y := box.y0; y < box.y1; y++ {
			oy := cover1(float64(y), y0, y1)
			if oy <= 0 {
				continue
			}
			row := y * stride
			if oy >= 1 && !in.empty() {
				for x := box.x0; x < in.x0; x++ {
					c.open(row+x*4, p, cover1(float64(x), x0, x1))
				}
				clear(c.pix[row+in.x0*4 : row+in.x1*4])
				for x := in.x1; x < box.x1; x++ {
					c.open(row+x*4, p, cover1(float64(x), x0, x1))
				}
				continue
			}
			for x := box.x0; x < box.x1; x++ {
				c.open(row+x*4, p, oy*cover1(float64(x), x0, x1))
			}
		}
	}
}

// cover1 is how much of the unit span [v, v+1) lies in [a, b).
func cover1(v, a, b float64) float64 {
	return math.Max(0, math.Min(1, math.Min(v+1, b)-math.Max(v, a)))
}

// open lowers the pixel at byte offset i to what p leaves with share f of it opened, never
// raising it, so a pixel another hole opened more stays as open.
func (c *canvas) open(i int, p premul, f float64) {
	if f <= 0 {
		return
	}
	cov := coverage(1 - f)
	px := c.pix[i : i+4 : i+4]
	for k := range 4 {
		px[k] = min(px[k], uint8(div255(uint32(p[k])*cov)))
	}
}
