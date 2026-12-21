package win32

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"math"
	"sort"

	"github.com/nathabonfim59/fazai/internal/desktop"
)

// monitor is one display as Windows lists it: its HMONITOR, whether it is the primary one, and
// the output fazai reports for it.
type monitor struct {
	handle  uintptr
	primary bool
	out     desktop.Output
}

// maxCaptureSide bounds each side of a captured rectangle (twice D3D11's largest texture), so
// width*height*4 stays far inside an int on 386 and one capture cannot ask for gigabytes.
const maxCaptureSide = 1 << 15

// maxCapturePixels bounds a capture's area: 1 GiB of RGBA.
const maxCapturePixels = 1 << 28

// outputRect turns a monitor rectangle in physical desktop pixels into fazai's layout rectangle.
// The subtraction runs in 64 bits so an extreme rectangle cannot wrap into a plausible size.
func outputRect(left, top, right, bottom int32) (desktop.Rect, error) {
	w := int64(right) - int64(left)
	h := int64(bottom) - int64(top)
	if w <= 0 || h <= 0 || w > maxCaptureSide || h > maxCaptureSide {
		return desktop.Rect{}, fmt.Errorf("win32: monitor rectangle (%d,%d)-(%d,%d) is not usable", left, top, right, bottom)
	}
	return desktop.Rect{X: float64(left), Y: float64(top), W: float64(w), H: float64(h)}, nil
}

// sortMonitors puts monitors in layout order: left to right, then top to bottom, like the
// compositor layouts on Linux. Ties keep the order Windows listed them in.
func sortMonitors(ms []monitor) {
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := ms[i].out.Logical, ms[j].out.Logical
		if a.X != b.X {
			return a.X < b.X
		}
		return a.Y < b.Y
	})
}

// markFocused marks the monitor whose handle is fg as focused. When fg is zero or names no listed
// monitor (no foreground window, or it is on a monitor that just went away), the primary monitor
// is the focused one.
func markFocused(ms []monitor, fg uintptr) {
	found := false
	if fg != 0 {
		for i := range ms {
			if ms[i].handle == fg {
				found = true
				break
			}
		}
	}
	for i := range ms {
		if found {
			ms[i].out.Focused = ms[i].handle == fg
		} else {
			ms[i].out.Focused = ms[i].primary
		}
	}
}

// pickOutput returns the output named name, or for "" the focused output, or the first one when
// none is focused. A name that is not listed (a disconnected monitor) is an error, never another
// monitor.
func pickOutput(outs []desktop.Output, name string) (desktop.Output, error) {
	if len(outs) == 0 {
		return desktop.Output{}, errors.New("win32: no monitors")
	}
	for _, o := range outs {
		if (name == "" && o.Focused) || (name != "" && o.Name == name) {
			return o, nil
		}
	}
	if name != "" {
		return desktop.Output{}, fmt.Errorf("win32: no output named %q", name)
	}
	return outs[0], nil
}

// pixelRect returns r as whole physical pixels for GDI, refusing fractions, empty or oversized
// rectangles and positions outside int32.
func pixelRect(r desktop.Rect) (x, y, w, h int32, err error) {
	whole := func(v float64) bool { return v == math.Trunc(v) && v >= math.MinInt32 && v <= math.MaxInt32 }
	if !whole(r.X) || !whole(r.Y) || !whole(r.W) || !whole(r.H) ||
		r.W <= 0 || r.H <= 0 || r.W > maxCaptureSide || r.H > maxCaptureSide || r.W*r.H > maxCapturePixels ||
		r.X+r.W > math.MaxInt32 || r.Y+r.H > math.MaxInt32 {
		return 0, 0, 0, 0, fmt.Errorf("win32: capture area %+v is not usable", r)
	}
	return int32(r.X), int32(r.Y), int32(r.W), int32(r.H), nil
}

// captureOutput captures o with Desktop Duplication unless gdiOnly, and with gdi when duplication
// is unavailable, failed or is backing off. The first fallback since duplication last worked is
// logged once. A caller that gave up meanwhile gets its context error instead of a GDI blit.
func captureOutput(ctx context.Context, o desktop.Output, gdiOnly bool, dx *dxgiCapturer, gdi func(x, y, w, h int32) (*image.RGBA, error)) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	x, y, w, h, err := pixelRect(o.Logical)
	if err != nil {
		return nil, err
	}
	if !gdiOnly {
		img, err := dx.capture(o.Name, int(w), int(h))
		if err == nil {
			return img, nil
		}
		if dx.noteFallback() {
			slog.Debug("win32: desktop duplication unavailable; capturing with GDI", "output", o.Name, "err", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	img, err := gdi(x, y, w, h)
	if err != nil {
		return nil, err
	}
	if b := img.Bounds(); b.Dx() != int(w) || b.Dy() != int(h) {
		return nil, fmt.Errorf("win32: captured %dx%d for a %dx%d monitor", b.Dx(), b.Dy(), w, h)
	}
	return img, nil
}

// maxMonitors bounds one enumeration; a desktop reporting more is refused, not cut short.
const maxMonitors = 64

// monitorCollector gathers the HMONITORs of one EnumDisplayMonitors call.
type monitorCollector struct {
	handles  []uintptr
	overflow bool
}

// add records h and reports whether enumeration should continue.
func (c *monitorCollector) add(h uintptr) bool {
	if len(c.handles) >= maxMonitors {
		c.overflow = true
		return false
	}
	c.handles = append(c.handles, h)
	return true
}

// result returns a copy of the handles, or an error when the desktop listed too many.
func (c *monitorCollector) result() ([]uintptr, error) {
	if c.overflow {
		return nil, fmt.Errorf("win32: more than %d monitors", maxMonitors)
	}
	return append([]uintptr(nil), c.handles...), nil
}
