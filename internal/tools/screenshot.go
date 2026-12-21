package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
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
			"coordinates as pixels in the returned image: (0,0) is its top-left corner.",
		args: []argSpec{
			{name: "output", typ: "string", desc: "Output name to capture (see the inventory); default: the focused output"},
		},
		prepare: prepareScreenshot,
	}
}

func prepareScreenshot(r *Registry, _ context.Context, args map[string]any) (Prepared, error) {
	want := argStr(args, "output")
	gen := r.generation()
	return Prepared{
		Step: core.Step{Tool: "screenshot", Title: "Looking at the screen"},
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			if r.deps.Screen == nil {
				return mcp.CallResult{}, errors.New("tools: screen is unavailable")
			}
			if r.generation() != gen {
				return mcp.CallResult{}, errors.New("tools: conversation reset since this call was prepared; prepare again")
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
			img, err := scaleDown(ctx, cap.Image, maxImageEdge)
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			var buf bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			if err := enc.Encode(&buf, img); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: encode screenshot: %w", err)
			}
			ib := img.Bounds()
			if err := r.recordShot(ctx, gen, cap.Output.Name, shot{
				rect: cap.Output.Logical, scale: cap.Output.Scale, w: ib.Dx(), h: ib.Dy(),
			}); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			return mcp.CallResult{Content: []mcp.Content{
				{Type: "text", Text: inventory(outs, cap.Output, ib)},
				{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/png"},
			}}, nil
		},
	}, nil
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
