package tray

import (
	"math"
	"sync"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Pixmap is one icon size in StatusNotifierItem IconPixmap form: square ARGB32 pixels in
// network byte order (A, R, G, B per pixel, row-major). Data is shared cache storage; treat
// it as immutable.
type Pixmap struct {
	Width  int32
	Height int32
	Data   []byte
}

// iconSizes are the tray icon sizes SNI hosts ask for, smallest to largest.
var iconSizes = []int32{16, 22, 32, 44, 64}

// superSamples is the supersampling grid per axis (4x4 samples per output pixel).
const superSamples = 4

// Pixmaps returns the tray icon set for this snapshot, one Pixmap per size in ascending
// order. Rendering is pure Go: no GTK, no display, no cgo. Missing sizes render on first
// use and are cached by state, Yolo flag and size, so call Pixmaps from the D-Bus worker
// and keep the returned slices immutable.
func (s Snapshot) Pixmaps() []Pixmap {
	out := make([]Pixmap, len(iconSizes))
	for i, size := range iconSizes {
		out[i] = Pixmap{Width: size, Height: size, Data: cachedIcon(s.State, s.Yolo, size)}
	}
	return out
}

// AppIcon is the program's own icon, the idle tray icon at any size. It is not cached.
func AppIcon(size int32) Pixmap {
	return Pixmap{Width: size, Height: size, Data: renderIcon(core.StateIdle, false, size)}
}

type iconKey struct {
	state core.State
	yolo  bool
	size  int32
}

var (
	iconMu    sync.Mutex
	iconCache = map[iconKey][]byte{}
)

// normalizedState folds unrecognized states into idle so arbitrary state strings cannot
// grow the icon cache or reach an incomplete paint path.
func normalizedState(state core.State) core.State {
	switch state {
	case core.StateIdle, core.StateListening, core.StateTranscribing, core.StateThinking,
		core.StateActing, core.StateWaiting, core.StatePaused, core.StateDone, core.StateError:
		return state
	}
	return core.StateIdle
}

// cachedIcon returns the immutable bytes for one key, rendering only on a cache miss.
// Rendering is tiny and pure, so the lock stays held for one miss: concurrent callers wait
// briefly and all get the same immutable slice instead of rendering duplicates.
func cachedIcon(state core.State, yolo bool, size int32) []byte {
	k := iconKey{state: normalizedState(state), yolo: yolo, size: size}
	iconMu.Lock()
	defer iconMu.Unlock()
	if data, ok := iconCache[k]; ok {
		return data
	}
	data := renderIcon(k.state, yolo, size)
	iconCache[k] = data
	return data
}

// iconPaint is the per-icon state hoisted out of the per-sample loop.
type iconPaint struct {
	state  core.State
	accent style.RGB
	yolo   bool
}

// renderIcon draws the rounded-square plate and its foreground at size x size pixels.
func renderIcon(state core.State, yolo bool, size int32) []byte {
	accent, _ := style.Accent(state)
	paint := iconPaint{state: state, accent: accent.Dot, yolo: yolo}

	n := int(size)
	total := superSamples * superSamples
	data := make([]byte, n*n*4)

	for py := 0; py < n; py++ {
		for px := 0; px < n; px++ {
			var sumR, sumG, sumB, covered int
			for sy := 0; sy < superSamples; sy++ {
				y := (float64(py) + (float64(sy)+0.5)/superSamples) / float64(size)
				for sx := 0; sx < superSamples; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/superSamples) / float64(size)
					c, ok := sampleIcon(paint, x, y)
					if !ok {
						continue
					}
					covered++
					sumR += int(c.R)
					sumG += int(c.G)
					sumB += int(c.B)
				}
			}
			if covered == 0 {
				continue
			}
			off := (py*n + px) * 4
			data[off] = byte(clampByte((255*covered + total/2) / total))
			data[off+1] = byte(clampByte((sumR + covered/2) / covered))
			data[off+2] = byte(clampByte((sumG + covered/2) / covered))
			data[off+3] = byte(clampByte((sumB + covered/2) / covered))
		}
	}
	return data
}

// clampByte bounds an integer channel value so the conversion to byte cannot wrap.
func clampByte(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

// sampleIcon returns the color of one subpixel point in normalized coordinates. ok is false
// outside the rounded-square plate, which stays transparent.
func sampleIcon(p iconPaint, x, y float64) (style.RGB, bool) {
	if roundRectSDF(0.5, 0.5, 0.5, 0.5, 0.22, x, y) > 0 {
		return style.RGB{}, false
	}
	if p.yolo && pointInPoly(x, y, yoloMarker) {
		return style.HUDMuted, true
	}
	if c, ok := sampleMark(p, x, y); ok {
		return c, true
	}
	return style.HUDPlate, true
}

// sampleMark returns the state's foreground shape at x, y.
func sampleMark(p iconPaint, x, y float64) (style.RGB, bool) {
	switch p.state {
	case core.StateListening:
		if micBody(x, y) || micStand(x, y) {
			return p.accent, true
		}
	case core.StateTranscribing:
		if waveform(x, y) {
			return p.accent, true
		}
	case core.StateThinking:
		if thinkingDots(x, y) {
			return p.accent, true
		}
	case core.StateActing:
		if pointInPoly(x, y, boltPoly) {
			return p.accent, true
		}
	case core.StateWaiting:
		if pointInPoly(x, y, attentionPoly) {
			if attentionMark(x, y) {
				return style.HUDPlate, true
			}
			return p.accent, true
		}
	case core.StatePaused:
		if pauseBars(x, y) {
			return p.accent, true
		}
	case core.StateDone:
		if segmentSDF(0.28, 0.54, 0.44, 0.70, 0.105, x, y) <= 0 ||
			segmentSDF(0.44, 0.70, 0.72, 0.36, 0.105, x, y) <= 0 {
			return p.accent, true
		}
	case core.StateError:
		if segmentSDF(0.31, 0.37, 0.67, 0.73, 0.10, x, y) <= 0 ||
			segmentSDF(0.67, 0.37, 0.31, 0.73, 0.10, x, y) <= 0 {
			return p.accent, true
		}
	default:
		return capsuleMark(x, y)
	}
	return style.RGB{}, false
}

// capsuleMark is the square adaptation of the capsule brand mark: a pill outline with the
// blue status dot and light bar, used when idle.
func capsuleMark(x, y float64) (style.RGB, bool) {
	const ring = 0.075
	outer := roundRectSDF(0.5, 0.5, 0.34, 0.19, 0.19, x, y)
	inner := roundRectSDF(0.5, 0.5, 0.34-ring, 0.19-ring, 0.19-ring, x, y)
	if outer <= 0 && inner > 0 {
		return style.HUDMuted, true
	}
	if circleSDF(0.34, 0.5, 0.075, x, y) <= 0 {
		return style.HUDFocus, true
	}
	if roundRectSDF(0.61, 0.5, 0.14, 0.045, 0.045, x, y) <= 0 {
		return style.HUDLabel, true
	}
	return style.RGB{}, false
}

func micBody(x, y float64) bool {
	return roundRectSDF(0.5, 0.385, 0.095, 0.155, 0.095, x, y) <= 0
}

func micStand(x, y float64) bool {
	if y >= 0.42 {
		d := math.Hypot(x-0.5, y-0.40)
		if d <= 0.215 && d >= 0.145 {
			return true
		}
	}
	if segmentSDF(0.5, 0.615, 0.5, 0.70, 0.07, x, y) <= 0 {
		return true
	}
	return segmentSDF(0.35, 0.725, 0.65, 0.725, 0.07, x, y) <= 0
}

func waveform(x, y float64) bool {
	centers := [3]float64{0.33, 0.5, 0.67}
	halves := [3]float64{0.11, 0.19, 0.14}
	for i, cx := range centers {
		if roundRectSDF(cx, 0.51, 0.052, halves[i], 0.052, x, y) <= 0 {
			return true
		}
	}
	return false
}

func thinkingDots(x, y float64) bool {
	return circleSDF(0.32, 0.51, 0.066, x, y) <= 0 ||
		circleSDF(0.5, 0.51, 0.066, x, y) <= 0 ||
		circleSDF(0.68, 0.51, 0.066, x, y) <= 0
}

func pauseBars(x, y float64) bool {
	return roundRectSDF(0.38, 0.5, 0.06, 0.22, 0.06, x, y) <= 0 ||
		roundRectSDF(0.62, 0.5, 0.06, 0.22, 0.06, x, y) <= 0
}

func attentionMark(x, y float64) bool {
	return roundRectSDF(0.5, 0.47, 0.045, 0.105, 0.045, x, y) <= 0 ||
		circleSDF(0.5, 0.675, 0.045, x, y) <= 0
}

var (
	boltPoly = [][2]float64{
		{0.58, 0.18}, {0.33, 0.54}, {0.48, 0.54},
		{0.42, 0.82}, {0.67, 0.44}, {0.52, 0.44},
	}
	attentionPoly = [][2]float64{
		{0.5, 0.19}, {0.17, 0.79}, {0.83, 0.79},
	}
	yoloMarker = [][2]float64{
		{0.81, 0.065}, {0.68, 0.255}, {0.94, 0.255},
	}
)

func pointInPoly(x, y float64, pts [][2]float64) bool {
	inside := false
	j := len(pts) - 1
	for i := 0; i < len(pts); i++ {
		xi, yi := pts[i][0], pts[i][1]
		xj, yj := pts[j][0], pts[j][1]
		if (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi {
			inside = !inside
		}
		j = i
	}
	return inside
}

// roundRectSDF is the signed distance to a rounded rectangle centered at cx, cy.
func roundRectSDF(cx, cy, hw, hh, r, x, y float64) float64 {
	qx := math.Abs(x-cx) - hw + r
	qy := math.Abs(y-cy) - hh + r
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
}

func circleSDF(cx, cy, r, x, y float64) float64 {
	return math.Hypot(x-cx, y-cy) - r
}

func segmentSDF(x1, y1, x2, y2, thick, x, y float64) float64 {
	dx, dy := x2-x1, y2-y1
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = ((x-x1)*dx + (y-y1)*dy) / l2
		t = math.Max(0, math.Min(1, t))
	}
	return math.Hypot(x-(x1+t*dx), y-(y1+t*dy)) - thick/2
}
