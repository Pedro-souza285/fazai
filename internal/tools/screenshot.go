package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strings"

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
	return Prepared{
		Step: core.Step{Tool: "screenshot", Title: "Looking at the screen"},
		Run: func(ctx context.Context) (mcp.CallResult, error) {
			if r.deps.Screen == nil {
				return mcp.CallResult{}, errors.New("tools: screen is unavailable")
			}
			var outs []desktop.Output
			var cap desktop.Capture
			err := r.deps.Overlay.HideForCapture(ctx, func() error {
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
				return nil
			})
			if err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: screenshot: %w", err)
			}
			if cap.Image == nil || cap.Image.Bounds().Empty() {
				return mcp.CallResult{}, errors.New("tools: screenshot: empty capture")
			}
			img := scaleDown(cap.Image, maxImageEdge)
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
				return mcp.CallResult{}, fmt.Errorf("tools: encode screenshot: %w", err)
			}
			ib := img.Bounds()
			r.recordShot(cap.Output.Name, shot{rect: cap.Output.Logical, w: ib.Dx(), h: ib.Dy()})
			return mcp.CallResult{Content: []mcp.Content{
				{Type: "text", Text: inventory(outs, cap.Output, ib)},
				{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/jpeg"},
			}}, nil
		},
	}, nil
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
// downscale to maxEdge using area averaging (readable text, no aliasing).
func scaleDown(src *image.RGBA, maxEdge int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	long := max(sw, sh)
	if long <= maxEdge {
		return src
	}
	f := float64(maxEdge) / float64(long)
	dw := max(1, int(math.Round(float64(sw)*f)))
	dh := max(1, int(math.Round(float64(sh)*f)))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		y0, y1 := float64(y)/f, float64(y+1)/f
		sy0, sy1 := int(math.Floor(y0)), int(math.Ceil(y1))
		for x := 0; x < dw; x++ {
			x0, x1 := float64(x)/f, float64(x+1)/f
			sx0, sx1 := int(math.Floor(x0)), int(math.Ceil(x1))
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
