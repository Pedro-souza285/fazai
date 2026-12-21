package winhud

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// reset makes c a transparent w×h canvas, reusing its buffer when it is large enough.
func (c *canvas) reset(w, h int) error {
	if err := c.resize(w, h); err != nil {
		return err
	}
	clear(c.pix)
	return nil
}

func pixelAt(c *canvas, x, y int) premul {
	i := (y*c.w + x) * 4
	return premul{c.pix[i], c.pix[i+1], c.pix[i+2], c.pix[i+3]}
}

func newTestCanvas(t *testing.T, w, h int) *canvas {
	t.Helper()
	c := &canvas{}
	if err := c.reset(w, h); err != nil {
		t.Fatal(err)
	}
	return c
}

// premultiplied checks the invariant every operation keeps: no channel exceeds alpha.
func premultiplied(t *testing.T, name string, c *canvas) {
	t.Helper()
	for i := 0; i < len(c.pix); i += 4 {
		a := c.pix[i+3]
		if c.pix[i] > a || c.pix[i+1] > a || c.pix[i+2] > a {
			t.Fatalf("%s: pixel %d is %v, a channel above alpha", name, i/4, c.pix[i:i+4])
		}
	}
}

func TestCanvasBounds(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		ok   bool
	}{
		{1, 1, true}, {maxSide, 1, true}, {4096, 4096, true},
		{0, 1, false}, {1, 0, false}, {-1, 5, false}, {5, -1, false},
		{maxSide + 1, 1, false}, {1, maxSide + 1, false},
		{maxSide, maxSide, false}, // 256 MiB, past maxCanvasBytes
		{maxSide * 4, maxSide * 4, false},
	} {
		n, err := canvasBytes(tc.w, tc.h)
		if (err == nil) != tc.ok {
			t.Errorf("canvasBytes(%d, %d) = %d, %v; want ok %v", tc.w, tc.h, n, err, tc.ok)
		}
		if err == nil && n != tc.w*tc.h*4 {
			t.Errorf("canvasBytes(%d, %d) = %d", tc.w, tc.h, n)
		}
		c := &canvas{}
		if err := c.reset(tc.w, tc.h); (err == nil) != tc.ok {
			t.Errorf("reset(%d, %d): %v", tc.w, tc.h, err)
		}
	}
}

func TestCanvasReuseAndClear(t *testing.T) {
	c := newTestCanvas(t, 64, 32)
	c.fillRoundRect(c.bounds(), 0, opaque(style.HUDPlate))
	before := &c.pix[0]
	if err := c.reset(16, 16); err != nil {
		t.Fatal(err)
	}
	if &c.pix[0] != before {
		t.Error("a smaller reset reallocated")
	}
	for i, b := range c.pix {
		if b != 0 {
			t.Fatalf("reset left byte %d = %d", i, b)
		}
	}
	if allocs := testing.AllocsPerRun(20, func() { _ = c.reset(32, 32) }); allocs != 0 {
		t.Errorf("reset within capacity allocates %v", allocs)
	}
	c.drop()
	if c.w != 0 || c.h != 0 || len(c.pix) != 0 || cap(c.pix) == 0 {
		t.Errorf("drop: %d×%d len %d cap %d", c.w, c.h, len(c.pix), cap(c.pix))
	}
}

func TestOverIsSourceOver(t *testing.T) {
	c := newTestCanvas(t, 1, 1)
	white := opaque(style.RGB{R: 0xff, G: 0xff, B: 0xff})
	c.over(0, white, 0xff)
	if got := pixelAt(c, 0, 0); got != white {
		t.Fatalf("opaque over transparent = %v", got)
	}
	c.over(0, opaque(style.RGB{}), 128) // half black over white
	got := pixelAt(c, 0, 0)
	if got[3] != 0xff || got[0] < 126 || got[0] > 128 {
		t.Errorf("half black over white = %v, want ~127 opaque", got)
	}
	c2 := newTestCanvas(t, 1, 1)
	c2.over(0, white, 64)
	if got := pixelAt(c2, 0, 0); got != (premul{64, 64, 64, 64}) {
		t.Errorf("quarter white over transparent = %v, want premultiplied 64", got)
	}
	c2.over(0, white, 0)
	if got := pixelAt(c2, 0, 0); got != (premul{64, 64, 64, 64}) {
		t.Errorf("zero coverage changed the pixel: %v", got)
	}
}

func TestDiv255(t *testing.T) {
	for x := uint32(0); x <= 255*255; x++ {
		want := (x*2 + 255) / 510 // round half up
		if got := div255(x); got != want {
			t.Fatalf("div255(%d) = %d, want %d", x, got, want)
		}
	}
}

// Shapes clip to the canvas whatever their rectangle: nothing panics and nothing is written
// outside the shape's own rectangle.
func TestShapesClip(t *testing.T) {
	p := opaque(style.HUDPrimaryFill)
	rects := []pxRect{
		{-50, -50, 10, 10}, {30, 10, 90, 70}, {-10, 5, 70, 15}, {5, 5, 5, 20}, {10, 10, 0, 0},
		{-1 << 20, -1 << 20, 1 << 20, 1 << 20}, {39, 19, 41, 21},
	}
	for _, r := range rects {
		for name, draw := range map[string]func(c *canvas){
			"fill":    func(c *canvas) { c.fillRoundRect(r, 6, p) },
			"stroke":  func(c *canvas) { c.strokeInside(r, 6, 1.5, p) },
			"ellipse": func(c *canvas) { c.fillEllipse(r, p) },
			"mask": func(c *canvas) {
				if r.w() > 0 && r.w() < 1000 && r.h() > 0 && r.h() < 1000 {
					m := mask{cov: make([]byte, r.w()*r.h()), w: r.w(), h: r.h()}
					for i := range m.cov {
						m.cov[i] = 0xff
					}
					c.drawMask(m, r.x0, r.y0, p)
				}
			},
		} {
			c := newTestCanvas(t, 40, 20)
			draw(c)
			premultiplied(t, name, c)
			for y := range c.h {
				for x := range c.w {
					inside := x >= r.x0 && x < r.x1 && y >= r.y0 && y < r.y1
					if !inside && pixelAt(c, x, y)[3] != 0 {
						t.Fatalf("%s %v wrote outside at (%d, %d)", name, r, x, y)
					}
				}
			}
		}
	}
}

func TestRoundRectCornersAndInterior(t *testing.T) {
	c := newTestCanvas(t, 100, 40)
	p := opaque(style.HUDPlate)
	c.fillRoundRect(c.bounds(), 14, p)
	if a := pixelAt(c, 0, 0)[3]; a != 0 {
		t.Errorf("corner alpha %d, want 0", a)
	}
	if got := pixelAt(c, 50, 20); got != p {
		t.Errorf("interior %v, want %v", got, p)
	}
	if got := pixelAt(c, 50, 0); got != p {
		t.Errorf("top edge middle %v, want opaque", got)
	}
	// The antialiased corner has a partial pixel.
	partial := false
	for x := range 14 {
		if a := pixelAt(c, x, 2)[3]; a > 0 && a < 0xff {
			partial = true
		}
	}
	if !partial {
		t.Error("corner has no antialiased pixel")
	}
}

func TestStrokeInsideKeepsTheInterior(t *testing.T) {
	c := newTestCanvas(t, 100, 40)
	c.strokeInside(c.bounds(), 14, 1, opaque(style.HUDHairline))
	if a := pixelAt(c, 50, 0)[3]; a != 0xff {
		t.Errorf("top border alpha %d, want opaque", a)
	}
	if a := pixelAt(c, 50, 1)[3]; a != 0 {
		t.Errorf("one pixel in alpha %d, want 0", a)
	}
	if a := pixelAt(c, 50, 20)[3]; a != 0 {
		t.Errorf("interior alpha %d", a)
	}
	premultiplied(t, "stroke", c)
}

func TestMaskClipsAtNegativeOrigins(t *testing.T) {
	c := newTestCanvas(t, 4, 4)
	m := mask{cov: []byte{1, 2, 3, 4, 5, 6, 7, 8, 9}, w: 3, h: 3}
	c.drawMask(m, -1, -1, opaque(style.RGB{R: 0xff, G: 0xff, B: 0xff}))
	// (0, 0) gets the mask's (1, 1) coverage, 5.
	if got := pixelAt(c, 0, 0); got[3] != 5 {
		t.Errorf("(0,0) = %v, want coverage 5", got)
	}
	if got := pixelAt(c, 2, 2); got[3] != 0 {
		t.Errorf("(2,2) = %v, outside the mask", got)
	}
}

func TestCopyRectAndPut(t *testing.T) {
	src := newTestCanvas(t, 10, 10)
	src.fillRoundRect(pxRect{2, 2, 6, 6}, 0, opaque(style.HUDLabel))
	tile := &canvas{}
	if err := tile.copyRect(src, pxRect{2, 2, 6, 6}); err == nil {
		t.Error("copyRect resized an unsized destination")
	}
	if err := tile.resize(4, 4); err != nil {
		t.Fatal(err)
	}
	if err := tile.copyRect(src, pxRect{2, 2, 5, 6}); err == nil {
		t.Error("copyRect into a wrongly sized destination accepted")
	}
	if a := testing.AllocsPerRun(10, func() { _ = tile.copyRect(src, pxRect{2, 2, 6, 6}) }); a != 0 {
		t.Errorf("copyRect allocates %v", a)
	}
	if err := tile.copyRect(src, pxRect{2, 2, 6, 6}); err != nil {
		t.Fatal(err)
	}
	if tile.w != 4 || tile.h != 4 || pixelAt(tile, 0, 0) != opaque(style.HUDLabel) {
		t.Fatalf("tile %d×%d %v", tile.w, tile.h, pixelAt(tile, 0, 0))
	}
	for _, r := range []pxRect{{-1, 0, 2, 2}, {8, 8, 11, 9}, {3, 3, 3, 5}} {
		if err := tile.copyRect(src, r); err == nil {
			t.Errorf("copyRect %v outside or empty accepted", r)
		}
	}
	dst := newTestCanvas(t, 5, 5)
	dst.put(src, -2, -2) // src (2..6) lands at dst (0..4)
	if pixelAt(dst, 0, 0) != opaque(style.HUDLabel) || pixelAt(dst, 4, 4)[3] != 0 {
		t.Errorf("put at a negative origin: %v %v", pixelAt(dst, 0, 0), pixelAt(dst, 4, 4))
	}
	dst.put(src, 100, 100) // wholly outside: nothing, no panic
}
