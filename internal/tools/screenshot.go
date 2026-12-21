package tools

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/desktop"
	"github.com/nathabonfim59/fazai/internal/mcp"
)

func screenshotDef() *toolDef {
	return &toolDef{
		name: "screenshot",
		desc: "Take a screenshot of one output (monitor) and see what is on it. Returns an image " +
			"plus an inventory of every output. Pointer tools (click, drag, scroll, move) take " +
			"coordinates as pixels in the returned image, with (0,0) at its top-left corner. " +
			"For a closer look, pass x, y, width and height as a box in pixels of that output's last " +
			"screenshot. The box comes back at up to native resolution and is never enlarged. It must " +
			"cover at least 16 native pixels on each side. Pointer coordinates then refer to the " +
			"zoomed image until the next screenshot of that output.",
		args: []argSpec{
			{name: "output", typ: "string", desc: "Output name to capture, as listed in the inventory. Defaults to the focused output, or for a zoom to the output of the last screenshot."},
			{name: "x", typ: "number", desc: "Zoom box left edge in pixels of the output's last screenshot. Give x, y, width and height together."},
			{name: "y", typ: "number", desc: "Zoom box top edge in pixels of the output's last screenshot."},
			{name: "width", typ: "number", desc: "Zoom box width in pixels of the output's last screenshot. It must cover at least 16 native pixels."},
			{name: "height", typ: "number", desc: "Zoom box height in pixels of the output's last screenshot. It must cover at least 16 native pixels."},
		},
		prepare: prepareScreenshot,
	}
}

// zoomArgs are the screenshot arguments that together select a zoom box: all or none.
var zoomArgs = []string{"x", "y", "width", "height"}

// minZoomPixels is the smallest zoom side in native captured pixels: a smaller crop is too few
// pixels to read anything from, so it is refused rather than widened.
const minZoomPixels = 16

func prepareScreenshot(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
	want := argStr(args, "output")
	gen := r.generation()
	var zoom *zoomBox
	switch n := countArgs(args, zoomArgs); n {
	case 0:
	case len(zoomArgs):
		z, err := r.prepareZoom(args)
		if err != nil {
			return Prepared{}, err
		}
		zoom, want, gen = &z, z.out, z.gen
	default:
		return Prepared{}, errors.New("tools: screenshot: a zoom needs all of x, y, width and height")
	}
	title := "Looking at the screen"
	if zoom != nil {
		title = "Looking closer"
	}
	return Prepared{
		Step: core.Step{Tool: "screenshot", Title: title},
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			if r.deps.Screen == nil {
				return mcp.CallResult{}, errors.New("tools: screen is unavailable")
			}
			if r.generation() != gen {
				return mcp.CallResult{}, errors.New("tools: conversation reset since this call was prepared; prepare again")
			}
			if zoom != nil {
				if err := r.checkZoomBase(gen, zoom); err != nil {
					return mcp.CallResult{}, err
				}
			}
			var outs []desktop.Output
			var cap desktop.Capture
			err := r.deps.Overlay.HideForCapture(ctx, func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				var err error
				if outs, err = r.deps.Screen.Outputs(ctx); err != nil {
					return fmt.Errorf("list outputs: %w", err)
				}
				name := want
				if name == "" {
					name = focusedOutput(outs)
				}
				if name != "" && findOutput(outs, name) == nil {
					return fmt.Errorf("no output %q", name)
				}
				if cap, err = r.deps.Screen.Capture(ctx, name); err != nil {
					return err
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				return nil
			})
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			if err := checkCapture(outs, cap, want); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			if !validRGBA(cap.Image) {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", errInvalidRGBA)
			}
			b := cap.Image.Bounds()
			// The full image's metadata; a zoom narrows src, view and nat to its box.
			src, view := cap.Image, cap.Output.Logical
			nat := image.Rect(0, 0, b.Dx(), b.Dy())
			var base uint64
			if zoom != nil {
				// Generation and revision again, then geometry, before any pixel is cut.
				if err := r.checkZoomBase(gen, zoom); err != nil {
					return mcp.CallResult{}, err
				}
				if src, view, err = zoom.crop(cap); err != nil {
					return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
				}
				nat, base = zoom.nat, zoom.base.rev
			}
			sb := src.Bounds()
			dw, dh, err := fitImage(sb.Dx(), sb.Dy(), maxImageEdge, maxImageTokens)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			img, err := scaleTo(ctx, src, dw, dh)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			data, err := encodePNG(ctx, img)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: encode screenshot: %w", err)
			}
			ib := img.Bounds()
			text := inventory(outs, cap.Output, ib)
			if zoom != nil {
				text += fmt.Sprintf("This image is a zoom of output %s covering logical rect (%g,%g) %gx%g. Pointer coordinates on %s now refer to this zoomed image. Take a screenshot without a box to see the whole output again.\n",
					cap.Output.Name, view.X, view.Y, view.W, view.H, cap.Output.Name)
			}
			// The whole result is built first, so the locked check in recordShot is the last step
			// and nothing after it can fail.
			res := mcp.CallResult{Content: []mcp.Content{
				{Type: "text", Text: text},
				{Type: "image", Data: base64.StdEncoding.EncodeToString(data), MimeType: "image/png"},
			}}
			if err := r.recordShot(ctx, gen, cap.Output.Name, shot{
				rect: view, out: cap.Output.Logical, scale: cap.Output.Scale,
				nat: nat, nw: b.Dx(), nh: b.Dy(), w: ib.Dx(), h: ib.Dy(),
			}, base); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			return res, nil
		},
	}, nil
}

func countArgs(args map[string]any, keys []string) int {
	n := 0
	for _, k := range keys {
		if _, ok := args[k]; ok {
			n++
		}
	}
	return n
}

// zoomBox is a validated zoom request: the output, the generation and the shot its box was drawn
// on, and the native pixels the box covers. That shot must still be the output's latest, and
// its geometry must still hold, when the zoom is captured.
type zoomBox struct {
	out  string
	gen  uint64
	base shot
	nat  image.Rectangle // native pixels to cut, relative to the capture's Min
}

// prepareZoom grounds a zoom box in the last screenshot of the named output, or of the last
// captured output. Like every pointer argument, the box must lie inside that image: it is never
// clamped.
func (r *Registry) prepareZoom(args map[string]any) (zoomBox, error) {
	out, err := r.shotOutput(args)
	if err != nil {
		return zoomBox{}, err
	}
	s, gen, err := r.shotFor(out)
	if err != nil {
		return zoomBox{}, err
	}
	x, y, w, h := argFloat(args, "x"), argFloat(args, "y"), argFloat(args, "width"), argFloat(args, "height")
	if _, err := groundRect("screenshot", s, out, x, y, w, h); err != nil {
		return zoomBox{}, err
	}
	nat, err := zoomNative(s, x, y, w, h)
	if err != nil {
		return zoomBox{}, fmt.Errorf("tools: screenshot: %w", err)
	}
	return zoomBox{out: out, gen: gen, base: s, nat: nat}, nil
}

// zoomNative maps an image-pixel box of shot s to the native pixels it touches: floor of the
// first edge, ceil of the last, inside s.nat. Rounding is monotone, so a box inside the image
// cannot map past s.nat; the result is still checked and refused, never clamped.
func zoomNative(s shot, x, y, w, h float64) (image.Rectangle, error) {
	if s.w < 1 || s.h < 1 || s.nat.Empty() {
		return image.Rectangle{}, errors.New("the last screenshot has no pixels to zoom into")
	}
	nw, nh := float64(s.nat.Dx()), float64(s.nat.Dy())
	x0 := math.Floor(x * nw / float64(s.w))
	x1 := math.Ceil((x + w) * nw / float64(s.w))
	y0 := math.Floor(y * nh / float64(s.h))
	y1 := math.Ceil((y + h) * nh / float64(s.h))
	if !finiteAll(x0, x1, y0, y1) || x0 < 0 || y0 < 0 || x1 > nw || y1 > nh || x0 >= x1 || y0 >= y1 {
		return image.Rectangle{}, fmt.Errorf("zoom box (%g, %g) %gx%g does not map inside the captured pixels", x, y, w, h)
	}
	// Each bound is a whole number in [0, nw] or [0, nh], both ints, so the conversions are exact.
	rc := image.Rect(int(x0), int(y0), int(x1), int(y1)).Add(s.nat.Min)
	if rc.Dx() < minZoomPixels || rc.Dy() < minZoomPixels {
		return image.Rectangle{}, fmt.Errorf("zoom box covers %dx%d captured pixels; make it at least %d on each side", rc.Dx(), rc.Dy(), minZoomPixels)
	}
	return rc, nil
}

// checkZoomBase refuses a zoom whose generation was reset or whose base shot is no longer the
// output's latest: its box was drawn on an image the model is no longer looking at.
func (r *Registry) checkZoomBase(gen uint64, z *zoomBox) error {
	r.mu.Lock()
	reset := gen != r.gen
	cur, ok := r.shots[z.out]
	r.mu.Unlock()
	if reset {
		return errors.New("tools: conversation reset since this call was prepared; prepare again")
	}
	if !ok || cur.rev != z.base.rev {
		return fmt.Errorf("tools: output %q has a newer screenshot than the one this zoom box was drawn on; zoom again on the new one", z.out)
	}
	return nil
}

// crop cuts the zoom's native pixels out of a fresh capture of its output and returns them with
// the logical rectangle those pixels cover. The output's logical rectangle, scale and native
// capture size must match the base shot, or the box no longer means the same pixels.
func (z *zoomBox) crop(c desktop.Capture) (*image.RGBA, desktop.Rect, error) {
	o := c.Output
	if o.Logical != z.base.out || o.Scale != z.base.scale {
		return nil, desktop.Rect{}, fmt.Errorf("output %q moved or rescaled since the screenshot the zoom box was drawn on; take a new screenshot", o.Name)
	}
	if !validRGBA(c.Image) {
		return nil, desktop.Rect{}, errInvalidRGBA
	}
	b := c.Image.Bounds()
	if b.Dx() != z.base.nw || b.Dy() != z.base.nh {
		return nil, desktop.Rect{}, fmt.Errorf("output %q now captures %dx%d pixels, not %dx%d; take a new screenshot", o.Name, b.Dx(), b.Dy(), z.base.nw, z.base.nh)
	}
	if !z.nat.In(image.Rect(0, 0, b.Dx(), b.Dy())) || z.nat.Empty() {
		return nil, desktop.Rect{}, fmt.Errorf("zoom pixels %v are outside the %dx%d capture", z.nat, b.Dx(), b.Dy())
	}
	sub, ok := c.Image.SubImage(z.nat.Add(b.Min)).(*image.RGBA)
	if !ok || !validRGBA(sub) || sub.Bounds().Size() != z.nat.Size() {
		return nil, desktop.Rect{}, errInvalidRGBA
	}
	// The view is exactly the native pixels cut, mapped back through the whole output.
	// Multiplying before dividing keeps whole-pixel scales exact.
	nw, nh := float64(b.Dx()), float64(b.Dy())
	view := desktop.Rect{
		X: o.Logical.X + float64(z.nat.Min.X)*o.Logical.W/nw, Y: o.Logical.Y + float64(z.nat.Min.Y)*o.Logical.H/nh,
		W: float64(z.nat.Dx()) * o.Logical.W / nw, H: float64(z.nat.Dy()) * o.Logical.H / nh,
	}
	if !finiteAll(view.X, view.Y, view.W, view.H) || !(view.W > 0) || !(view.H > 0) {
		return nil, desktop.Rect{}, fmt.Errorf("zoom of output %q has no usable logical area", o.Name)
	}
	return sub, view, nil
}

// checkCapture rejects a capture that is not exactly the requested output, is missing from the
// inventory, has unusable geometry, or carries empty or missing pixels.
func checkCapture(outs []desktop.Output, cap desktop.Capture, want string) error {
	if cap.Image == nil || cap.Image.Bounds().Empty() {
		return errors.New("empty capture")
	}
	if want != "" && cap.Output.Name != want {
		return fmt.Errorf("asked for output %q but captured %q", want, cap.Output.Name)
	}
	o := findOutput(outs, cap.Output.Name)
	if o == nil {
		return fmt.Errorf("captured output %q is not in the output inventory", cap.Output.Name)
	}
	if o.Logical != cap.Output.Logical || o.Scale != cap.Output.Scale {
		return fmt.Errorf("output %q geometry changed mid-capture", cap.Output.Name)
	}
	r := cap.Output.Logical
	if !(r.W > 0) || !(r.H > 0) || !finiteAll(r.X, r.Y, r.W, r.H) {
		return fmt.Errorf("output %q has invalid logical rectangle %v", cap.Output.Name, r)
	}
	if !(cap.Output.Scale > 0) || math.IsNaN(cap.Output.Scale) || math.IsInf(cap.Output.Scale, 0) {
		return fmt.Errorf("output %q has invalid scale %v", cap.Output.Name, cap.Output.Scale)
	}
	return nil
}

func finiteAll(v ...float64) bool {
	for _, f := range v {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
	}
	return true
}

func findOutput(outs []desktop.Output, name string) *desktop.Output {
	for i := range outs {
		if outs[i].Name == name {
			return &outs[i]
		}
	}
	return nil
}

func focusedOutput(outs []desktop.Output) string {
	for _, o := range outs {
		if o.Focused {
			return o.Name
		}
	}
	if len(outs) > 0 {
		return outs[0].Name
	}
	return ""
}

// inventory describes every output and the returned image's pixel convention.
func inventory(outs []desktop.Output, imaged desktop.Output, ib image.Rectangle) string {
	var b strings.Builder
	b.WriteString("Outputs:\n")
	for _, o := range outs {
		fmt.Fprintf(&b, "- %s", o.Name)
		if o.Label != "" && o.Label != o.Name {
			fmt.Fprintf(&b, " (%s)", o.Label)
		}
		fmt.Fprintf(&b, ": logical rect (%g,%g) %gx%g", o.Logical.X, o.Logical.Y, o.Logical.W, o.Logical.H)
		if o.Focused {
			b.WriteString(", focused")
		}
		if o.Name == imaged.Name {
			b.WriteString(", this image")
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "The image is %dx%d pixels of output %s. Give coordinates as pixels in this image: (0,0) is the top-left, (%d,%d) the bottom-right corner.\n",
		ib.Dx(), ib.Dy(), imaged.Name, ib.Dx()-1, ib.Dy()-1)
	return b.String()
}

// scaleDown returns src unchanged when its long edge already fits, else an aspect-preserving
// downscale to maxEdge by area averaging (see scaleTo). It fails on a canceled ctx, an invalid src
// or a nonpositive maxEdge even when no resize is needed, so a canceled call never succeeds.
func scaleDown(ctx context.Context, src *image.RGBA, maxEdge int) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxEdge <= 0 {
		return nil, fmt.Errorf("scale: invalid max edge %d", maxEdge)
	}
	if !validRGBA(src) {
		return nil, errInvalidRGBA
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	long := max(sw, sh)
	if long <= maxEdge {
		return src, nil
	}
	f := float64(maxEdge) / float64(long)
	// f < 1, so both rounded sizes stay within the source and scaleTo never upscales.
	dw := max(1, int(math.Round(float64(sw)*f)))
	dh := max(1, int(math.Round(float64(sh)*f)))
	return scaleTo(ctx, src, dw, dh)
}

var errInvalidRGBA = errors.New("scale: invalid source image")

// scaleTo downscales src to exactly dw x dh by area averaging over independent x/y source ratios,
// with sampling bounded to the source rect. Equal dimensions return src itself, keeping its
// origin; larger or nonpositive ones are an error. A scaled result is a new image at (0,0).
//
// Every destination pixel sums the same terms in the same order as the straightforward filter
// (rows of the footprint, then columns; w = wx*wy, then channel*w), so the bytes do not depend on
// the number of workers. Column footprints depend only on x and are computed once; rows are
// claimed by up to maxScaleWorkers goroutines, each writing only its own rows of dst.
//
// ctx is checked before any work, during the column precomputation, before every row, every
// scaleCheckTerms source terms across a row's footprints, every scaleCheckTerms/width source rows
// inside one footprint at least that large, and after the workers join: a canceled call returns
// ctx.Err() and never a partial image. One source row is never split, and the row budget restarts
// before a footprint is summed, so the longest unpolled run is at most
// 2*max(scaleCheckTerms, source width) terms.
func scaleTo(ctx context.Context, src *image.RGBA, dw, dh int) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !validRGBA(src) {
		return nil, errInvalidRGBA
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if dw <= 0 || dh <= 0 || dw > sw || dh > sh {
		return nil, fmt.Errorf("scale: cannot scale %dx%d to %dx%d", sw, sh, dw, dh)
	}
	if dw == sw && dh == sh {
		return src, nil
	}
	// Independent ratios: rounded odd dimensions make sw/dw and sh/dh differ slightly.
	rx := float64(sw) / float64(dw)
	ry := float64(sh) / float64(dh)

	// One fixed-size span per destination column, whatever the aspect ratio or footprint width.
	cols := make([]span, dw)
	for x := range cols {
		if x%scaleCheckCols == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		x0, x1 := float64(x)*rx, math.Min(float64(x+1)*rx, float64(sw))
		cols[x] = footprint(x0, x1, sw)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// dw*dh*4 cannot overflow: dw <= sw, dh <= sh, and validRGBA bounded sw*4*sh by len(src.Pix).
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	var next atomic.Int64
	var stop atomic.Bool
	work := func() {
		for !stop.Load() {
			y := int(next.Add(1) - 1)
			if y >= dh {
				return
			}
			if !scaleRow(ctx, src, dst, y, ry, cols) {
				stop.Store(true)
				return
			}
		}
	}
	workers := min(runtime.GOMAXPROCS(0), dh, maxScaleWorkers)
	var wg sync.WaitGroup
	for range workers - 1 {
		wg.Go(work)
	}
	work()
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return dst, nil
}

const (
	// maxScaleWorkers caps the goroutines one scale uses: past a few, memory bandwidth rather than
	// arithmetic limits the filter, and the rest of the desktop keeps its CPUs.
	maxScaleWorkers = 8
	// scaleCheckCols and scaleCheckTerms bound the work between two ctx checks.
	scaleCheckCols  = 4096
	scaleCheckTerms = 1 << 18
)

// scaleRow filters destination row y of dst from src, reporting false if ctx was canceled.
func scaleRow(ctx context.Context, src, dst *image.RGBA, y int, ry float64, cols []span) bool {
	if ctx.Err() != nil {
		return false
	}
	sh := src.Rect.Dy()
	y0, y1 := float64(y)*ry, math.Min(float64(y+1)*ry, float64(sh))
	r := footprint(y0, y1, sh)
	out := dst.Pix[y*dst.Stride : y*dst.Stride+len(cols)*4]
	origin := src.Rect.Min
	terms := 0
	for x, c := range cols {
		// c.n <= sw and r.n <= sh, so the product is at most the source pixel count.
		if terms += c.n * r.n; terms >= scaleCheckTerms {
			terms = 0
			if ctx.Err() != nil {
				return false
			}
		}
		// A footprint past the budget (a huge source behind few destination pixels) is also polled
		// every pollRows source rows while it is summed; ordinary footprints skip this entirely.
		pollRows := 0
		if c.n*r.n >= scaleCheckTerms {
			pollRows = max(1, scaleCheckTerms/c.n)
		}
		var rr, gg, bb, aa, tot float64
		for j := range r.n {
			if pollRows > 0 && j > 0 && j%pollRows == 0 && ctx.Err() != nil {
				return false
			}
			wy := r.weight(j)
			if wy <= 0 {
				continue
			}
			line := src.Pix[src.PixOffset(origin.X, origin.Y+r.first+j):]
			for i := range c.n {
				w := c.weight(i) * wy
				if w <= 0 {
					continue
				}
				o := (c.first + i) * 4
				p := line[o : o+4 : o+4]
				rr += float64(p[0]) * w
				gg += float64(p[1]) * w
				bb += float64(p[2]) * w
				aa += float64(p[3]) * w
				tot += w
			}
		}
		if tot > 0 {
			q := out[x*4 : x*4+4 : x*4+4]
			q[0] = uint8(rr/tot + 0.5)
			q[1] = uint8(gg/tot + 0.5)
			q[2] = uint8(bb/tot + 0.5)
			q[3] = uint8(aa/tot + 0.5)
		}
	}
	return true
}

// span is the source footprint of one destination column or row: n source indices from first.
// Only the two end weights are stored. For an interior index s, floor(a0) < s and s+1 < ceil(a1)
// give s >= a0 and s+1 <= a1, so the overlap min(a1, s+1) - max(a0, s) is exactly (s+1) - s = 1
// (indices are far below 2^53), and storage stays constant however wide the footprint is.
type span struct {
	first, n int
	w0, wn   float64
}

// footprint is the per-pixel weight computation of the area filter: the overlap of [s, s+1) with
// [a0, a1), for s from floor(a0) to ceil(a1) bounded to n.
func footprint(a0, a1 float64, n int) span {
	s0, s1 := int(math.Floor(a0)), min(int(math.Ceil(a1)), n)
	sp := span{first: s0, n: max(0, s1-s0)}
	if sp.n > 0 {
		sp.w0 = math.Min(a1, float64(s0+1)) - math.Max(a0, float64(s0))
		sp.wn = math.Min(a1, float64(s1)) - math.Max(a0, float64(s1-1))
	}
	return sp
}

// weight is the overlap weight of source index first+i, for 0 <= i < n.
func (sp span) weight(i int) float64 {
	switch i {
	case 0:
		return sp.w0
	case sp.n - 1:
		return sp.wn
	}
	return 1
}

// validRGBA reports whether src is non-nil, has a non-empty Rect whose size does not overflow, a
// stride that holds a row, and a Pix long enough for its last row, so code may index Pix directly.
// Offsets are relative to Pix[0], as image.RGBA.PixOffset computes them, so any origin qualifies.
func validRGBA(src *image.RGBA) bool {
	// Empty first: an inverted Rect can wrap Dx/Dy positive.
	if src == nil || src.Rect.Empty() {
		return false
	}
	w := src.Rect.Max.X - src.Rect.Min.X
	h := src.Rect.Max.Y - src.Rect.Min.Y
	// Max > Min here, so a difference past MaxInt wraps negative.
	if w <= 0 || h <= 0 || w > math.MaxInt/4 {
		return false
	}
	row := w * 4
	if src.Stride < row {
		return false
	}
	if h-1 > (math.MaxInt-row)/src.Stride {
		return false
	}
	return (h-1)*src.Stride+row <= len(src.Pix)
}
