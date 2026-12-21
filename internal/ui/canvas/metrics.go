package canvas

import "github.com/nathabonfim59/fazai/internal/ui/style"

// Overlay drawing metrics in logical px, shared by the GTK canvas and the Windows HUD so both
// overlays draw the same shapes.
//
// Every shape and ring is a double stroke: a dark halo under a coloured core, so it reads over
// both dark and light desktops. The core is a component against the halo it touches and needs
// 3:1 whatever lies below: at HaloAlpha 0.9 the halo over white is #212121, 3.67:1 against the
// accent (0.6 left #6b6b6b, 1.2:1). The halo stays inside scene.StrokePad, which the scene used
// to decide which outputs a shape reaches.
const (
	StrokeCore = 3.0
	StrokeHalo = StrokeCore + 2*style.Space2
	HaloAlpha  = 0.9
	DimAlpha   = 0.45 // the backdrop a highlight lays outside its cut-outs
	PlateAlpha = 0.92 // label backing plate
	DotRadius  = style.StatusDot / 2
	DotHalo    = style.Space2
	RectRadius = style.RadiusMD
)

// Label metrics in logical px. The bubble sits LabelGap below-right of its anchor dot, flips
// to the other side of the anchor when it would cross the output edge, and is then moved inside
// the output. Text wraps at the HUD panel width for a readable measure and is cut only where it
// would run past the output's height.
const (
	LabelGap    = style.Space8
	LabelMargin = style.Space8
	LabelPadX   = style.Space8
	LabelPadY   = style.Space4
	LabelRadius = style.RadiusLG
	LabelWrapW  = style.PanelMaxW
)
