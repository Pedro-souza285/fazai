package winhud

import (
	"fmt"
	"math"

	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Surface bounds. A capsule is at most a monitor wide and a share of it high, so these only
// stop a corrupt size from asking for gigabytes; DIB sections are checked against the same
// limits before Windows allocates them.
const (
	maxSide        = 8192
	maxCanvasBytes = 64 << 20
)

// pxRect is a half-open rectangle in device pixels: x0 <= x < x1, y0 <= y < y1.
type pxRect struct{ x0, y0, x1, y1 int }

func (r pxRect) w() int { return r.x1 - r.x0 }
func (r pxRect) h() int { return r.y1 - r.y0 }

func (r pxRect) empty() bool { return r.x1 <= r.x0 || r.y1 <= r.y0 }

func (r pxRect) intersect(o pxRect) pxRect {
	r = pxRect{max(r.x0, o.x0), max(r.y0, o.y0), min(r.x1, o.x1), min(r.y1, o.y1)}
	if r.empty() {
		return pxRect{}
	}
	return r
}

// premul is one premultiplied BGRA pixel, the byte order UpdateLayeredWindow reads.
type premul [4]uint8

// opaque is a style color as a fully opaque pixel.
func opaque(c style.RGB) premul { return premul{c.B, c.G, c.R, 0xff} }

// canvas is a premultiplied BGRA image, top-down rows of w*4 bytes.
type canvas struct {
	pix  []byte
	w, h int
}

// canvasBytes is the buffer size of a w×h surface, or an error when it is empty or past the
// bounds. Every product is checked before it is formed, so it cannot overflow a 32-bit int.
func canvasBytes(w, h int) (int, error) {
	if w <= 0 || h <= 0 || w > maxSide || h > maxSide || w > maxCanvasBytes/4/h {
		return 0, fmt.Errorf("winhud: surface %d×%d is empty or too large", w, h)
	}
	return w * h * 4, nil
}

// resize makes c w×h without clearing what the reused buffer held: for a caller that overwrites
// every byte.
func (c *canvas) resize(w, h int) error {
	n, err := canvasBytes(w, h)
	if err != nil {
		return err
	}
	if cap(c.pix) < n {
		c.pix = make([]byte, n)
	}
	c.pix, c.w, c.h = c.pix[:n], w, h
	return nil
}

// drop empties c and keeps its buffer for the next frame.
func (c *canvas) drop() { c.pix, c.w, c.h = c.pix[:0], 0, 0 }

func (c *canvas) bounds() pxRect { return pxRect{0, 0, c.w, c.h} }

// copyRect copies the pixels of src at r into c, which must already be r's size; r must lie
// inside src. It never resizes c.
func (c *canvas) copyRect(src *canvas, r pxRect) error {
	if r.empty() || r.intersect(src.bounds()) != r {
		return fmt.Errorf("winhud: copy of %v outside a %d×%d surface", r, src.w, src.h)
	}
	if c.w != r.w() || c.h != r.h() || len(c.pix) != c.w*c.h*4 {
		return fmt.Errorf("winhud: copy of %v into a %d×%d surface", r, c.w, c.h)
	}
	for y := range r.h() {
		s := ((r.y0+y)*src.w + r.x0) * 4
		copy(c.pix[y*c.w*4:(y+1)*c.w*4], src.pix[s:s+c.w*4])
	}
	return nil
}

// put copies src whole into c with its top-left at (x, y), clipped to c.
func (c *canvas) put(src *canvas, x, y int) {
	r := pxRect{x, y, x + src.w, y + src.h}.intersect(c.bounds())
	for py := r.y0; py < r.y1; py++ {
		s := ((py-y)*src.w + r.x0 - x) * 4
		d := (py*c.w + r.x0) * 4
		copy(c.pix[d:d+r.w()*4], src.pix[s:s+r.w()*4])
	}
}

// div255 is x/255 rounded, exact for x up to 255*255.
func div255(x uint32) uint32 { return (x + 128 + (x+128)>>8) >> 8 }

// over composites p at coverage cov (0..255) over the pixel at byte offset i (Porter-Duff
// source-over on premultiplied values).
func (c *canvas) over(i int, p premul, cov uint32) {
	if cov == 0 {
		return
	}
	px := c.pix[i : i+4 : i+4]
	if cov == 0xff && p[3] == 0xff {
		px[0], px[1], px[2], px[3] = p[0], p[1], p[2], p[3]
		return
	}
	inv := 0xff - div255(uint32(p[3])*cov)
	for k := range 4 {
		px[k] = uint8(min(0xff, div255(uint32(p[k])*cov)+div255(uint32(px[k])*inv)))
	}
}

// coverage turns the signed distance v of a pixel centre inside an edge (positive inside)
// into its antialiased coverage: one pixel of ramp.
func coverage(v float64) uint32 {
	switch {
	case v <= 0:
		return 0
	case v >= 1:
		return 0xff
	}
	return uint32(v*0xff + 0.5)
}

// roundRect is a rounded rectangle in continuous device coordinates: its centre, half sizes
// and corner radius.
type roundRect struct{ cx, cy, hw, hh, rad float64 }

func newRoundRect(r pxRect, rad float64) roundRect {
	hw, hh := float64(r.w())/2, float64(r.h())/2
	return roundRect{float64(r.x0) + hw, float64(r.y0) + hh, hw, hh, cornerRadius(r, rad)}
}

// inset is the same shape lw pixels smaller on every side, concentric.
func (s roundRect) inset(lw float64) roundRect {
	return roundRect{s.cx, s.cy, max(0, s.hw-lw), max(0, s.hh-lw), max(0, s.rad-lw)}
}

// dist is the signed distance from (px, py) to the shape's edge: negative inside.
func (s roundRect) dist(px, py float64) float64 {
	qx := math.Abs(px-s.cx) - (s.hw - s.rad)
	qy := math.Abs(py-s.cy) - (s.hh - s.rad)
	return math.Hypot(max(qx, 0), max(qy, 0)) + min(max(qx, qy), 0) - s.rad
}

func cornerRadius(r pxRect, rad float64) float64 {
	return max(0, min(rad, float64(r.w())/2, float64(r.h())/2))
}

// fillRoundRect fills r, rounded by rad, with p.
func (c *canvas) fillRoundRect(r pxRect, rad float64, p premul) {
	shape := newRoundRect(r, rad)
	clip := r.intersect(c.bounds())
	for y := clip.y0; y < clip.y1; y++ {
		i := (y*c.w + clip.x0) * 4
		for x := clip.x0; x < clip.x1; x, i = x+1, i+4 {
			c.over(i, p, coverage(0.5-shape.dist(float64(x)+0.5, float64(y)+0.5)))
		}
	}
}

// strokeInside draws r's outline lw pixels wide just inside its rounded edge, so the border
// ends exactly where the fill does.
func (c *canvas) strokeInside(r pxRect, rad, lw float64, p premul) {
	outer := newRoundRect(r, rad)
	inner := outer.inset(lw)
	clip := r.intersect(c.bounds())
	for y := clip.y0; y < clip.y1; y++ {
		i := (y*c.w + clip.x0) * 4
		for x := clip.x0; x < clip.x1; x, i = x+1, i+4 {
			fx, fy := float64(x)+0.5, float64(y)+0.5
			out := coverage(0.5 - outer.dist(fx, fy))
			in := coverage(0.5 - inner.dist(fx, fy))
			if out > in {
				c.over(i, p, out-in)
			}
		}
	}
}

// fillEllipse fills the ellipse inscribed in r.
func (c *canvas) fillEllipse(r pxRect, p premul) {
	if r.empty() {
		return
	}
	rx, ry := float64(r.w())/2, float64(r.h())/2
	cx, cy := float64(r.x0)+rx, float64(r.y0)+ry
	clip := r.intersect(c.bounds())
	for y := clip.y0; y < clip.y1; y++ {
		i := (y*c.w + clip.x0) * 4
		for x := clip.x0; x < clip.x1; x, i = x+1, i+4 {
			dx, dy := (float64(x)+0.5-cx)/rx, (float64(y)+0.5-cy)/ry
			// Distance to the edge in pixels, scaled by the shorter radius.
			d := (math.Hypot(dx, dy) - 1) * min(rx, ry)
			c.over(i, p, coverage(0.5-d))
		}
	}
}

// mask is a coverage image, one byte per pixel (0 none, 255 full), w*h bytes.
type mask struct {
	cov  []byte
	w, h int
}

// drawMask composites p through m with m's top-left at (x, y), clipped to c.
func (c *canvas) drawMask(m mask, x, y int, p premul) {
	clip := pxRect{x, y, x + m.w, y + m.h}.intersect(c.bounds())
	for py := clip.y0; py < clip.y1; py++ {
		row := m.cov[(py-y)*m.w : (py-y+1)*m.w]
		i := (py*c.w + clip.x0) * 4
		for px := clip.x0; px < clip.x1; px, i = px+1, i+4 {
			c.over(i, p, uint32(row[px-x]))
		}
	}
}
