package tools

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

// A canceled call must fail even when the image already fits and no pixel work is needed.
func TestScaleDownNoResizeHonorsCanceledContext(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 3))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := scaleDown(ctx, src, 1280)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if got != nil {
		t.Fatal("canceled scaleDown returned an image")
	}
}

// refDims is phase 2's scaleDown sizing, kept here independently of production.
func refDims(sw, sh, maxEdge int) (int, int) {
	f := float64(maxEdge) / float64(max(sw, sh))
	return max(1, int(math.Round(float64(sw)*f))), max(1, int(math.Round(float64(sh)*f)))
}

// refScale is phase 2's straightforward area filter: every destination pixel recomputes its
// footprint and reads through RGBAAt, so sub-image origins and stride go through the image
// package rather than the production indexing.
func refScale(src *image.RGBA, dw, dh int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	rx := float64(sw) / float64(dw)
	ry := float64(sh) / float64(dh)
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := float64(y)*ry, math.Min(float64(y+1)*ry, float64(sh))
		sy0, sy1 := int(math.Floor(y0)), min(int(math.Ceil(y1)), sh)
		for x := 0; x < dw; x++ {
			x0, x1 := float64(x)*rx, math.Min(float64(x+1)*rx, float64(sw))
			sx0, sx1 := int(math.Floor(x0)), min(int(math.Ceil(x1)), sw)
			var rr, gg, bb, aa, tot float64
			for sy := sy0; sy < sy1; sy++ {
				wy := math.Min(y1, float64(sy+1)) - math.Max(y0, float64(sy))
				if wy <= 0 {
					continue
				}
				for sx := sx0; sx < sx1; sx++ {
					wx := math.Min(x1, float64(sx+1)) - math.Max(x0, float64(sx))
					w := wx * wy
					if w <= 0 {
						continue
					}
					c := src.RGBAAt(b.Min.X+sx, b.Min.Y+sy)
					rr += float64(c.R) * w
					gg += float64(c.G) * w
					bb += float64(c.B) * w
					aa += float64(c.A) * w
					tot += w
				}
			}
			if tot > 0 {
				dst.SetRGBA(x, y, color.RGBA{
					R: uint8(rr/tot + 0.5),
					G: uint8(gg/tot + 0.5),
					B: uint8(bb/tot + 0.5),
					A: uint8(aa/tot + 0.5),
				})
			}
		}
	}
	return dst
}

// fill writes a deterministic xorshift pattern with sharp edges and translucent alpha, so any
// rounding or ordering difference in the filter shows in the bytes.
func fill(p []byte, seed uint32) {
	s := seed
	for i := range p {
		s ^= s << 13
		s ^= s >> 17
		s ^= s << 5
		p[i] = uint8(s >> 24)
	}
}

func noisy(r image.Rectangle) *image.RGBA {
	img := image.NewRGBA(r)
	fill(img.Pix, 2463534242)
	return img
}

// padded builds an RGBA at origin (ox, oy) whose rows carry pad garbage bytes after the pixels,
// like padded BGRA capture rows, and whose Pix ends exactly at the last row's last pixel.
func padded(ox, oy, w, h, pad int) *image.RGBA {
	stride := w*4 + pad
	img := &image.RGBA{
		Pix:    make([]byte, (h-1)*stride+w*4),
		Stride: stride,
		Rect:   image.Rect(ox, oy, ox+w, oy+h),
	}
	fill(img.Pix, 88172645)
	return img
}

func sameImage(t *testing.T, name string, got, want *image.RGBA) {
	t.Helper()
	if got.Bounds() != want.Bounds() || got.Stride != want.Stride || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatalf("%s: differs from the reference filter (bounds %v vs %v)", name, got.Bounds(), want.Bounds())
	}
}

func TestScaleDownMatchesReference(t *testing.T) {
	sub := noisy(image.Rect(-40, -20, 2100, 1100))
	cases := []struct {
		name    string
		src     *image.RGBA
		maxEdge int
	}{
		{"1080p", noisy(image.Rect(0, 0, 1920, 1080)), 1280},
		{"odd sizes", noisy(image.Rect(0, 0, 1283, 721)), 1280},
		{"one past the edge", noisy(image.Rect(0, 0, 1281, 600)), 1280},
		{"tall", noisy(image.Rect(0, 0, 700, 3001)), 1280},
		{"wide strip", noisy(image.Rect(0, 0, 5120, 40)), 1280},
		{"extreme wide", noisy(image.Rect(0, 0, 100000, 2)), 1280},
		{"extreme tall", noisy(image.Rect(0, 0, 1, 5000)), 1280},
		{"one pixel out", noisy(image.Rect(0, 0, 3, 1)), 1},
		{"small edge", noisy(image.Rect(0, 0, 1000, 1000)), 7},
		{"subimage origin", sub.SubImage(image.Rect(37, -11, 37+1999, -11+1003)).(*image.RGBA), 1280},
		{"negative origin", sub.SubImage(image.Rect(-40, -20, -40+1501, -20+977)).(*image.RGBA), 1280},
		{"padded stride", padded(-5, 7, 1601, 903, 12), 1280},
		{"padded odd stride", padded(300, -200, 1299, 1301, 3), 1280},
	}
	for _, c := range cases {
		before := bytes.Clone(c.src.Pix)
		got, err := scaleDown(context.Background(), c.src, c.maxEdge)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		dw, dh := refDims(c.src.Bounds().Dx(), c.src.Bounds().Dy(), c.maxEdge)
		sameImage(t, c.name, got, refScale(c.src, dw, dh))
		if !bytes.Equal(c.src.Pix, before) {
			t.Fatalf("%s: scaleDown wrote to its source", c.name)
		}
	}
}

func TestScaleToMatchesReference(t *testing.T) {
	sub := noisy(image.Rect(-40, -20, 2100, 1100))
	cases := []struct {
		name   string
		src    *image.RGBA
		dw, dh int
	}{
		{"free aspect", noisy(image.Rect(0, 0, 1999, 1003)), 17, 900},
		{"width only", noisy(image.Rect(0, 0, 801, 33)), 800, 33},
		{"height only", noisy(image.Rect(0, 0, 33, 801)), 33, 799},
		{"to one pixel", noisy(image.Rect(0, 0, 640, 480)), 1, 1},
		{"subimage", sub.SubImage(image.Rect(-3, 9, 1200, 700)).(*image.RGBA), 601, 345},
		{"padded", padded(-9, -9, 777, 555, 20), 333, 222},
	}
	for _, c := range cases {
		got, err := scaleTo(context.Background(), c.src, c.dw, c.dh)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		sameImage(t, c.name, got, refScale(c.src, c.dw, c.dh))
	}
}

// Hand-computed bytes, independent of any filter implementation.
func TestScaleGoldenBytes(t *testing.T) {
	sq := image.NewRGBA(image.Rect(0, 0, 2, 2))
	copy(sq.Pix, []byte{
		10, 20, 30, 0, 50, 60, 70, 0,
		90, 100, 110, 255, 130, 140, 150, 255,
	})
	got, err := scaleTo(context.Background(), sq, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Equal quarters: (10+50+90+130)/4 = 70 …; alpha 510/4 = 127.5 rounds half up to 128.
	if want := []byte{70, 80, 90, 128}; !bytes.Equal(got.Pix, want) {
		t.Fatalf("2x2 to 1x1 = %v, want %v", got.Pix, want)
	}

	// 3x1 to 2x1: rx = 1.5, so column 0 is src0*1 + src1*0.5 and column 1 is src1*0.5 + src2*1.
	strip := image.NewRGBA(image.Rect(10, 20, 13, 21))
	copy(strip.Pix, []byte{0, 3, 255, 255, 90, 6, 0, 0, 180, 9, 255, 255})
	got, err = scaleDown(context.Background(), strip, 2)
	if err != nil {
		t.Fatal(err)
	}
	// R: 45/1.5 = 30, 225/1.5 = 150. G: 6/1.5 = 4, 12/1.5 = 8. B and A: 255/1.5 = 170.
	if want := []byte{30, 4, 170, 170, 150, 8, 170, 170}; got.Bounds() != image.Rect(0, 0, 2, 1) || !bytes.Equal(got.Pix, want) {
		t.Fatalf("3x1 to 2x1 = %v %v, want (0,0)-(2,1) %v", got.Bounds(), got.Pix, want)
	}
}

func TestScaleNoResizeReturnsSource(t *testing.T) {
	sub := noisy(image.Rect(0, 0, 50, 40)).SubImage(image.Rect(5, 6, 25, 36)).(*image.RGBA)
	got, err := scaleDown(context.Background(), sub, 30)
	if err != nil || got != sub {
		t.Fatalf("scaleDown on a fitting image = %p, %v; want the source itself", got, err)
	}
	got, err = scaleTo(context.Background(), sub, 20, 30)
	if err != nil || got != sub {
		t.Fatalf("scaleTo at equal dimensions = %p, %v; want the source itself", got, err)
	}
}

func TestScaleRejectsInvalidArguments(t *testing.T) {
	ctx := context.Background()
	src := noisy(image.Rect(0, 0, 40, 30))
	for _, d := range [][2]int{{0, 10}, {10, 0}, {-1, 10}, {10, -1}, {41, 30}, {40, 31}, {math.MaxInt, 1}} {
		if got, err := scaleTo(ctx, src, d[0], d[1]); err == nil || got != nil {
			t.Fatalf("scaleTo %v = %v, %v; want an error", d, got, err)
		}
	}
	for _, e := range []int{0, -1, math.MinInt} {
		if got, err := scaleDown(ctx, src, e); err == nil || got != nil {
			t.Fatalf("scaleDown maxEdge %d = %v, %v; want an error", e, got, err)
		}
	}
	short := noisy(image.Rect(0, 0, 2000, 10))
	short.Pix = short.Pix[:len(short.Pix)-1]
	for name, s := range map[string]*image.RGBA{"nil": nil, "empty": {}, "short Pix": short} {
		if got, err := scaleDown(ctx, s, 1280); !errors.Is(err, errInvalidRGBA) || got != nil {
			t.Fatalf("scaleDown %s = %v, %v; want errInvalidRGBA", name, got, err)
		}
		if got, err := scaleTo(ctx, s, 1, 1); !errors.Is(err, errInvalidRGBA) || got != nil {
			t.Fatalf("scaleTo %s = %v, %v; want errInvalidRGBA", name, got, err)
		}
	}
}

func TestValidRGBA(t *testing.T) {
	rect := func(x0, y0, x1, y1 int) image.Rectangle {
		// Built directly: image.Rect would canonicalize an inverted rectangle.
		return image.Rectangle{Min: image.Point{X: x0, Y: y0}, Max: image.Point{X: x1, Y: y1}}
	}
	base := image.NewRGBA(image.Rect(0, 0, 8, 6))
	cases := []struct {
		name string
		img  *image.RGBA
		want bool
	}{
		{"nil", nil, false},
		{"zero value", &image.RGBA{}, false},
		{"new", base, true},
		{"subimage", base.SubImage(image.Rect(2, 1, 7, 6)).(*image.RGBA), true},
		{"empty subimage", base.SubImage(image.Rect(9, 9, 12, 12)).(*image.RGBA), false},
		{"negative origin", &image.RGBA{Pix: make([]byte, 4*3*2), Stride: 12, Rect: rect(-3, -2, 0, 0)}, true},
		{"exact last row", &image.RGBA{Pix: make([]byte, 20*2+8), Stride: 20, Rect: rect(0, 0, 2, 3)}, true},
		{"short last row", &image.RGBA{Pix: make([]byte, 20*2+7), Stride: 20, Rect: rect(0, 0, 2, 3)}, false},
		{"inverted x", &image.RGBA{Pix: make([]byte, 64), Stride: 16, Rect: rect(4, 0, 1, 1)}, false},
		{"inverted y", &image.RGBA{Pix: make([]byte, 64), Stride: 16, Rect: rect(0, 4, 1, 1)}, false},
		// Dx = MinInt - MaxInt wraps to 1: only the Empty check catches it.
		{"inverted wrapping", &image.RGBA{Pix: make([]byte, 64), Stride: 16, Rect: rect(math.MaxInt, math.MaxInt, math.MinInt, math.MinInt)}, false},
		{"width overflows", &image.RGBA{Pix: make([]byte, 64), Stride: 16, Rect: rect(math.MinInt, 0, math.MaxInt, 1)}, false},
		{"width wraps to MinInt", &image.RGBA{Pix: make([]byte, 64), Stride: 16, Rect: rect(-1, 0, math.MaxInt, 1)}, false},
		{"height overflows", &image.RGBA{Pix: make([]byte, 64), Stride: 16, Rect: rect(0, math.MinInt, 1, math.MaxInt)}, false},
		{"row bytes overflow", &image.RGBA{Pix: make([]byte, 64), Stride: math.MaxInt, Rect: rect(0, 0, math.MaxInt/4+1, 1)}, false},
		{"stride below row", &image.RGBA{Pix: make([]byte, 64), Stride: 7, Rect: rect(0, 0, 2, 2)}, false},
		{"zero stride", &image.RGBA{Pix: make([]byte, 64), Stride: 0, Rect: rect(0, 0, 1, 1)}, false},
		{"negative stride", &image.RGBA{Pix: make([]byte, 64), Stride: -8, Rect: rect(0, 0, 1, 2)}, false},
		{"rows overflow", &image.RGBA{Pix: make([]byte, 64), Stride: math.MaxInt/2 + 1, Rect: rect(0, 0, 1, 3)}, false},
		{"nil Pix", &image.RGBA{Stride: 4, Rect: rect(0, 0, 1, 1)}, false},
	}
	for _, c := range cases {
		if got := validRGBA(c.img); got != c.want {
			t.Fatalf("%s: validRGBA = %v, want %v", c.name, got, c.want)
		}
	}
}

// countCtx reports cancellation from its (after+1)th Err call on, from any goroutine.
type countCtx struct {
	context.Context
	calls atomic.Int64
	after int64
}

func (c *countCtx) Err() error {
	if c.calls.Add(1) > c.after {
		return context.Canceled
	}
	return nil
}

func TestScaleCanceled(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	src := noisy(image.Rect(0, 0, 2000, 1500))
	if got, err := scaleDown(canceled, src, 1280); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("scaleDown = %v, %v; want context.Canceled", got, err)
	}
	if got, err := scaleTo(canceled, src, 2000, 1500); !errors.Is(err, context.Canceled) || got != nil {
		t.Fatalf("scaleTo at equal dimensions = %v, %v; want context.Canceled", got, err)
	}

	// Cancel at entry, around the precomputation and at several points among the 960 rows: every
	// call fails as a whole.
	for _, after := range []int64{0, 1, 2, 3, 4, 5, 20, 500, 900} {
		ctx := &countCtx{Context: context.Background(), after: after}
		if got, err := scaleDown(ctx, src, 1280); !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("cancel after %d checks: %v, %v; want context.Canceled and no image", after, got, err)
		}
	}
	ctx := &countCtx{Context: context.Background(), after: math.MaxInt64}
	got, err := scaleDown(ctx, src, 1280)
	if err != nil {
		t.Fatal(err)
	}
	sameImage(t, "never canceled", got, refScale(src, 1280, 960))
}

// One destination pixel covering a whole 1024x1024 source is one row, one column and a single
// footprint of about a million terms: ctx must be polled while that footprint is summed, not only
// around it. At most six checks (entry, precomputation, after it, row start, join and one spare)
// can happen outside the sum, so a cancel after six must still land and the run must check more
// than that in total.
func TestScaleCanceledInsideOneFootprint(t *testing.T) {
	src := noisy(image.Rect(0, 0, 1024, 1024))
	full := &countCtx{Context: context.Background(), after: math.MaxInt64}
	got, err := scaleTo(full, src, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	sameImage(t, "one footprint", got, refScale(src, 1, 1))
	if n := full.calls.Load(); n < 8 {
		t.Fatalf("ctx checked %d times over a 1M-term footprint, want several polls during the sum", n)
	}
	for _, after := range []int64{6, 7} {
		ctx := &countCtx{Context: context.Background(), after: after}
		if got, err := scaleTo(ctx, src, 1, 1); !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("cancel after %d checks = %v, %v; want context.Canceled and no image", after, got, err)
		}
	}
}

func TestScaleConcurrentCallersAndWorkerCount(t *testing.T) {
	src := noisy(image.Rect(0, 0, 1999, 1003))
	before := bytes.Clone(src.Pix)
	dw, dh := refDims(1999, 1003, 1280)
	want := refScale(src, dw, dh)

	var wg sync.WaitGroup
	results := make([]*image.RGBA, 8)
	errs := make([]error, 8)
	for i := range results {
		wg.Go(func() { results[i], errs[i] = scaleDown(context.Background(), src, 1280) })
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		sameImage(t, "concurrent caller", results[i], want)
	}
	if !bytes.Equal(src.Pix, before) {
		t.Fatal("concurrent scaleDown wrote to the shared source")
	}

	// One worker must produce the same bytes as many.
	prev := runtime.GOMAXPROCS(1)
	got, err := scaleDown(context.Background(), src, 1280)
	runtime.GOMAXPROCS(prev)
	if err != nil {
		t.Fatal(err)
	}
	sameImage(t, "single worker", got, want)
}
