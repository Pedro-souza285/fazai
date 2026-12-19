package style

// Spacing steps on the 4 pt grid. 2 exists only for tight title-to-description gaps;
// concentric capsule insets live below with the radii.
const (
	Space2  = 2
	Space4  = 4
	Space8  = 8
	Space12 = 12
	Space16 = 16
	Space24 = 24
	Space32 = 32
	Space48 = 48
)

// Layout metrics in logical px.
const (
	Gutter        = Space32 // section headings, row marks and controls
	RowInset      = Space16 // inside cards and the capsule text rail
	SectionGap    = Space24
	LabelGap      = Space8
	// SelectablePad pads a focusable selectable label: a 2px inset ring and a 2px gap to the text.
	SelectablePad = Space4
	HeaderH       = 56 // window pane header
	RowH          = 44
	RowHDescribed = 60 // a row with a title and a description
	RowHCompact   = 28 // menu row
	NavItemH      = 32
	SidebarW      = 200
)

// Radii. Inner capsule shapes are concentric: their radius is the shell radius minus the
// inset they sit at, derived here so the rule cannot drift.
const (
	RadiusXS = 2
	RadiusSM = 4
	RadiusMD = 6
	RadiusLG = 8
	RadiusXL = 10

	RadiusCapsule = 14 // one silhouette: a capsule that opens changes size, never corners

	CapsuleChipInset   = 4
	CapsuleRowInset    = 6
	CapsuleButtonInset = 8

	RadiusCapsuleChip   = RadiusCapsule - CapsuleChipInset   // 10
	RadiusCapsuleRow    = RadiusCapsule - CapsuleRowInset    // 8
	RadiusCapsuleButton = RadiusCapsule - CapsuleButtonInset // 6
)

// Capsule grammar in logical px. The 40 high island grows to a 44 banner or a panel bounded
// to PanelMinW..PanelMaxW.
const (
	IslandH        = 40
	BannerH        = 44
	BannerHTwoLine = 56
	PanelMinW      = 360
	PanelMaxW      = 420
	CapsuleHeaderH = 36
	CapsuleRowH    = 44
	CloseTarget    = 28
	StatusDot      = 8
	IconSize       = 16
	IconSpine      = 24

	// HUD placement margins from the output edge.
	HUDMarginTop    = 12
	HUDMarginBottom = 24
)

// TypeSpec is one role in the type scale: size, weight and line height in px, plus tracking
// (letter spacing) in px. GTK weights accept the exact numbers; line height is a minimum.
type TypeSpec struct {
	Size     int
	Weight   int
	Line     int
	Tracking float64
}

// The type scale by role. Tabular numbers ('tnum') go on anything that changes in place;
// TypeMono is for code, paths and commands only.
var (
	TypeHeadline    = TypeSpec{Size: 22, Weight: 600, Line: 28, Tracking: -0.3}
	TypeDisplay     = TypeSpec{Size: 18, Weight: 600, Line: 24}
	TypeBody        = TypeSpec{Size: 14, Weight: 400, Line: 21}
	TypeTitle       = TypeSpec{Size: 14, Weight: 500, Line: 21}
	TypeStrong      = TypeSpec{Size: 13, Weight: 530, Line: 20}
	TypeRowTitle    = TypeSpec{Size: 13, Weight: 440, Line: 20}
	TypeDescription = TypeSpec{Size: 12, Weight: 400, Line: 18}
	TypeMeta        = TypeSpec{Size: 11, Weight: 440, Line: 12}
	TypeMono        = TypeSpec{Size: 12, Weight: 400, Line: 18}
)
