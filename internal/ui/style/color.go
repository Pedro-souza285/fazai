package style

import (
	"fmt"

	"github.com/nathabonfim59/fazai/internal/core"
)

// RGB is an opaque sRGB color. Translucency is a paint-time concern; every token is
// expressed against the opaque fill below it.
type RGB struct {
	R, G, B uint8
}

// Hex renders c as "#rrggbb", the form GTK CSS and docs use.
func (c RGB) Hex() string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// Palette is one theme's surface and text colors.
type Palette struct {
	Base     RGB // window / sidebar background
	Panel    RGB // raised content panel
	Hover    RGB // hovered item and sidebar-selected fill
	Selected RGB // selected list row fill
	Button   RGB // secondary button fill
	Hairline RGB // borders and separators
	Text     RGB
	Muted    RGB
}

// The two themes. The window follows system appearance; the HUD always uses Dark.
var (
	Dark = Palette{
		Base:     RGB{0x08, 0x08, 0x08},
		Panel:    RGB{0x16, 0x16, 0x16},
		Hover:    RGB{0x21, 0x21, 0x21},
		Selected: RGB{0x2e, 0x2e, 0x2e},
		Button:   RGB{0x24, 0x24, 0x24},
		Hairline: RGB{0x28, 0x28, 0x28},
		Text:     RGB{0xfa, 0xfa, 0xfa},
		Muted:    RGB{0xae, 0xae, 0xae},
	}
	Light = Palette{
		Base:     RGB{0xfa, 0xfa, 0xfa},
		Panel:    RGB{0xff, 0xff, 0xff},
		Hover:    RGB{0xe6, 0xe6, 0xe6},
		Selected: RGB{0xeb, 0xeb, 0xeb},
		Button:   RGB{0xf0, 0xf0, 0xf0},
		Hairline: RGB{0xdb, 0xdb, 0xdb},
		Text:     RGB{0x11, 0x11, 0x11},
		Muted:    RGB{0x6b, 0x6b, 0x6b},
	}
)

// The named accent colors — each value lives once. The deep blue is Hex's glow; the lifted
// blue is the approved readable variant for dots and words on the dark plate.
var (
	listeningRed = RGB{0xff, 0x06, 0x09}
	thinkingGlow = RGB{0x0a, 0x2e, 0xad}
	thinkingMark = RGB{0x3b, 0x6c, 0xff}
	actingViolet = RGB{0x8b, 0x5c, 0xf6}
	waitingAmber = RGB{0xf5, 0xa5, 0x24}
	doneGreen    = RGB{0x30, 0xd1, 0x58}
	errorRed     = RGB{0xff, 0x45, 0x3a}
)

// StateColor is one accent in the roles it may appear in.
//
// Glow is the saturated color the Cairo dot field paints; it is decorative and carries no
// contrast requirement. Dot is the variant for status dots, icons and rings — a component
// against its surface. Text is the variant for colored labels on the plate.
type StateColor struct {
	Glow RGB
	Dot  RGB
	Text RGB
}

func flat(c RGB) StateColor { return StateColor{Glow: c, Dot: c, Text: c} }

// Transcribing and thinking share the blue family.
var blueAccent = StateColor{Glow: thinkingGlow, Dot: thinkingMark, Text: thinkingMark}

// StateColors is the accent for every busy or terminal HUD state, in stable order.
// core.StateIdle has no accent.
var StateColors = []struct {
	State core.State
	Color StateColor
}{
	{core.StateListening, flat(listeningRed)},
	{core.StateTranscribing, blueAccent},
	{core.StateThinking, blueAccent},
	{core.StateActing, flat(actingViolet)},
	{core.StateWaiting, flat(waitingAmber)},
	{core.StatePaused, flat(Dark.Muted)},
	{core.StateDone, flat(doneGreen)},
	{core.StateError, flat(errorRed)},
}

// Accent returns the colors for s, or false when the state carries none (idle).
func Accent(s core.State) (StateColor, bool) {
	for _, sc := range StateColors {
		if sc.State == s {
			return sc.Color, true
		}
	}
	return StateColor{}, false
}

// StateClass is the state class set on the .fazai-hud root, e.g. "fazai-thinking".
func StateClass(s core.State) string {
	return "fazai-" + string(s)
}

// The HUD's own fills and foregrounds. The capsule is always dark whatever the theme, so
// every value derives from the Dark palette or the named accents — never from Light.
var (
	HUDPlate        = Dark.Base     // capsule shell fill
	HUDRow          = Dark.Hover    // hover / pressed row fill inside the capsule
	HUDSelected     = Dark.Selected // selected list row fill inside the capsule
	HUDButton       = Dark.Button   // secondary button fill
	HUDHairline     = Dark.Hairline
	HUDEntryFill    = Dark.Panel // text entry and approval detail fill
	HUDLabel        = RGB{0xeb, 0xeb, 0xf0}
	HUDMuted        = Dark.Muted
	HUDFocus        = thinkingMark // focus ring; the readable blue
	HUDPrimaryFill  = Dark.Text    // the one primary action per screen
	HUDPrimaryText  = Light.Text
	HUDPrimaryHover = RGB{0xff, 0xff, 0xff}
)
