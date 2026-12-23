package layout

import (
	"math"

	"github.com/nathabonfim59/fazai/internal/core"
	"github.com/nathabonfim59/fazai/internal/ui/style"
)

// Edge is the output edge the capsule hangs from.
type Edge uint8

const (
	EdgeTop Edge = iota
	EdgeBottom
)

// ParseEdge reads the settings value: HUDBottom is the bottom edge, anything else the top.
func ParseEdge(e core.HUDEdge) Edge {
	if e == core.HUDBottom {
		return EdgeBottom
	}
	return EdgeTop
}

// Capsule metrics that are compositions of style tokens.
const (
	// IslandW is the resting capsule: lead mark, a short status label and its counter.
	IslandW = 5 * style.Space48
	// BannerW carries a line of live words or a step title.
	BannerW = style.PanelMinW
	// PanelW is the open capsule before the output bounds it.
	PanelW = (style.PanelMinW + style.PanelMaxW) / 2
	// Border is the capsule's CSS hairline, inside its outer size.
	Border = 1
	// ShadowPad is the transparent room around the capsule for its contact shadow, on every
	// side except the anchored edge, where the edge margin is the room instead.
	ShadowPad = style.Space24
	// OutputInset keeps an open panel this far from either side of a narrow output.
	OutputInset = style.Space24
	// MinWidth is the narrowest any capsule gets, even on a tiny output.
	MinWidth = style.IslandH * 3
	// maxHeightShare bounds a panel to this share of the output height.
	maxHeightShare = 0.6
)

// HeaderHeight is the header row's height inside the capsule's hairline. Island and banner
// are exactly their header, so their outer heights are the style's 40 and 44.
func HeaderHeight(shape Shape) int {
	switch shape {
	case Banner:
		return style.BannerH - 2*Border
	case Panel:
		return style.CapsuleHeaderH
	default:
		return style.IslandH - 2*Border
	}
}

// Width is the capsule's outer width for shape on an output outputW wide (0 if unknown).
func Width(shape Shape, outputW int) int {
	w := IslandW
	switch shape {
	case Hidden:
		return 0
	case Banner:
		w = BannerW
	case Panel:
		w = PanelW
	}
	if outputW > 0 {
		w = min(w, outputW-2*OutputInset)
	}
	return max(w, MinWidth)
}

// Height bounds a measured content height to the shape and output. Island and banner are
// exactly their header; a panel is its content, at most a share of the output.
func Height(shape Shape, measured, outputH int) int {
	switch shape {
	case Hidden:
		return 0
	case Island:
		return style.IslandH
	case Banner:
		return style.BannerH
	}
	h := max(measured+2*Border, style.CapsuleHeaderH+2*Border)
	if outputH > 0 {
		h = min(h, max(style.CapsuleHeaderH+2*Border, int(float64(outputH)*maxHeightShare)))
	}
	return h
}

// Padding is the transparent room the window keeps around the capsule.
type Padding struct {
	Top, Bottom, Side int
}

// Pad returns the window padding for edge: the anchored side is the HUD margin (12 top, 24
// bottom), so the layer surface itself needs no margin and the capsule sits exactly there.
func Pad(edge Edge) Padding {
	if edge == EdgeBottom {
		return Padding{Top: ShadowPad, Bottom: style.HUDMarginBottom, Side: ShadowPad}
	}
	return Padding{Top: style.HUDMarginTop, Bottom: ShadowPad, Side: ShadowPad}
}

// Rect is an integer rectangle in window coordinates.
type Rect struct {
	X, Y, W, H int
}

// Empty reports a rectangle with no area.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// OnMonitor places r, a rectangle in the window's surface coordinates, on the monitor. The
// surface is anchored only to edge with exclusive zone -1, so the compositor puts it flush
// against that edge and centres it across; sway and niri round an odd centring gap
// differently, by at most one pixel. A monitor or window without area, or an empty r,
// places nothing.
func OnMonitor(edge Edge, monW, monH, winW, winH int, r Rect) Rect {
	if r.Empty() || monW <= 0 || monH <= 0 || winW <= 0 || winH <= 0 {
		return Rect{}
	}
	x := (monW - winW) / 2
	y := 0
	if edge == EdgeBottom {
		y = monH - winH
	}
	return Rect{X: x + r.X, Y: y + r.Y, W: r.W, H: r.H}
}

// RoundOut returns the smallest integer rectangle containing the float rectangle, so the
// input region never cuts off the capsule's antialiased edge.
func RoundOut(x, y, w, h float64) Rect {
	if w <= 0 || h <= 0 || math.IsNaN(x+y+w+h) || math.IsInf(x+y+w+h, 0) {
		return Rect{}
	}
	x0, y0 := math.Floor(x), math.Floor(y)
	x1, y1 := math.Ceil(x+w), math.Ceil(y+h)
	return Rect{X: int(x0), Y: int(y0), W: int(x1 - x0), H: int(y1 - y0)}
}
