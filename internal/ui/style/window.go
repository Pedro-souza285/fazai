package style

import (
	_ "embed"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// WindowClass is the root class of the main window. Every rule in fazai-window.css hangs
// under it, so the window provider can load application-wide without touching the HUD.
const WindowClass = "fazai-window"

// The semantic classes the window stylesheet understands. Widgets use these names rather
// than hand-typing strings; fazai-window.css documents which class owns which box.
const (
	ClassSidebar     = "fz-sidebar"
	ClassNav         = "fz-nav" // a sidebar item; with ClassSelected it is the current page
	ClassPanel       = "fz-panel"
	ClassHeader      = "fz-header"
	ClassHeadline    = "fz-headline"
	ClassDisplay     = "fz-display"
	ClassBody        = "fz-body"
	ClassTitle       = "fz-title"
	ClassStrong      = "fz-strong"
	ClassRowTitle    = "fz-row-title"
	ClassDescription = "fz-description" // muted
	ClassMeta        = "fz-meta"        // muted
	ClassMono        = "fz-mono"
	ClassMuted       = "fz-muted"
	ClassTabular     = "fz-tabular" // numbers that change in place; combine with a type class
	ClassCard        = "fz-card"
	ClassRow         = "fz-row"
	ClassSelected    = "fz-selected" // the current nav item or the selected list row
	ClassPrimary     = "fz-primary"  // on a button: the one primary action per page
	ClassSegment     = "fz-segment"  // on a button: one segment of a segmented control
	ClassFocus       = "fz-focus"    // a custom focusable box that shows the keyboard ring
	ClassHairline    = "fz-hairline" // decorative separator
	// ClassSelectable is selectable text that takes keyboard focus: its padding
	// (SelectablePad) holds the inset ring; page code takes the padding off its margins.
	ClassSelectable = "fz-selectable"
)

// fazai-window.css is the authored window stylesheet; see fazai-hud.css for the scheme.
//
//go:embed fazai-window.css
var windowCSSSource string

// WindowCSS returns the window stylesheet for one appearance: the @fazai_window_* color
// defines generated from the Dark or Light palette plus the embedded fazai-window.css with
// every placeholder resolved. Each appearance is built once; later calls return the cached
// string without allocating. The host keeps one provider and swaps it when the system
// appearance changes.
func WindowCSS(light bool) string {
	slot := &windowCSS[0]
	if light {
		slot = &windowCSS[1]
	}
	slot.once.Do(func() { slot.css = buildWindowCSS(light) })
	return slot.css
}

var windowCSS [2]struct {
	once sync.Once
	css  string
}

func buildWindowCSS(light bool) string {
	defines := windowDefines(light)
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(defines)) {
		fmt.Fprintf(&b, "@define-color %s %s;\n", name, defines[name].Hex())
	}
	b.WriteByte('\n')
	// Window tokens first, so none can be eaten as a prefix of a shared @fz_* name.
	b.WriteString(substitute(substituteWindow(windowCSSSource)))
	return b.String()
}

// windowDefines maps every @fazai_window_* name to its color for one appearance. The names
// are a different namespace from the HUD's @fazai_*: named colors are display-global.
func windowDefines(light bool) map[string]RGB {
	p, primaryHover, buttonHover := Dark, HUDPrimaryHover, Dark.Selected
	if light {
		// The light primary is the near-black text color; its hover is the deepest existing
		// token. Of the two light gray fills, Hover is the one a Button fill can tell apart.
		p, primaryHover, buttonHover = Light, Dark.Base, Light.Hover
	}
	return map[string]RGB{
		"fazai_window_base":             p.Base,
		"fazai_window_panel":            p.Panel,
		"fazai_window_card":             p.Base, // sunken group inside the raised panel
		"fazai_window_hover":            p.Hover,
		"fazai_window_selected":         p.Selected,
		"fazai_window_nav_selected":     p.Hover,
		"fazai_window_button":           p.Button,
		"fazai_window_button_hover":     buttonHover,
		"fazai_window_hairline":         p.Hairline,
		"fazai_window_text":             p.Text,
		"fazai_window_muted":            p.Muted,
		"fazai_window_focus":            HUDFocus, // the readable blue works on both themes
		"fazai_window_primary_fill":     p.Text,
		"fazai_window_primary_text":     p.Base,
		"fazai_window_primary_hover":    primaryHover,
		"fazai_window_entry_fill":       p.Panel,
		"fazai_window_entry_border":     p.Muted, // a field's edge is a component, not a hairline
		"fazai_window_switch_off":       p.Muted,
		"fazai_window_switch_off_hover": mix(p.Muted, p.Text, 0.35),
		"fazai_window_switch_on":        p.Text,
		"fazai_window_switch_on_hover":  primaryHover,
		"fazai_window_knob":             p.Base,
	}
}

// mix blends a toward b by t (0..1) in sRGB.
func mix(a, b RGB, t float64) RGB {
	ch := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + (float64(y)-float64(x))*t)) }
	return RGB{ch(a.R, b.R), ch(a.G, b.G), ch(a.B, b.B)}
}

// Switch metrics, derived from the knob. The track is as tall as the knob plus its margin on
// each side and as wide as two knobs plus the same margins, so the knob always sits flush
// with the track's rounded ends.
const (
	switchKnob   = 16
	switchMargin = Space2
	switchH      = switchKnob + 2*switchMargin
	switchW      = 2*switchKnob + 2*switchMargin
)

var windowTokenRe = regexp.MustCompile(`@fz_win_[a-z0-9_]+`)

// windowTokens are the @fz_win_* placeholders. Every box that sets its own padding or border
// states its content size here so the inclusive size equals the token it is named for.
func windowTokens() map[string]string {
	t := map[string]string{
		"@fz_win_sidebar_w": px(SidebarW),
		"@fz_win_nav_h":     px(NavItemH),
		"@fz_win_nav_pad_x": px(Space12),
		"@fz_win_header_h":  px(HeaderH),
		"@fz_win_gutter":    px(Gutter),

		// A described row is title + gap + description tall; the vertical padding is what
		// brings that to RowHDescribed, and the min height is what brings a plain row to RowH.
		"@fz_win_row_pad_y":     px(rowPadY()),
		"@fz_win_row_content_h": px(RowH - 2*rowPadY()),
		"@fz_win_row_inset":     px(RowInset),

		"@fz_win_control_h":       px(controlH),
		"@fz_win_control_pad_x":   px(Space12),
		"@fz_win_segment_pad_x":   px(Space8),
		"@fz_win_entry_content_h": px(controlH - 2),
		"@fz_win_entry_pad_x":     px(Space8),

		"@fz_win_disabled_opacity": strconv.FormatFloat(DisabledOpacity, 'f', -1, 64),

		"@fz_win_selectable_pad": px(SelectablePad),

		// Window controls: an IconSize icon padded to a TitleButton square.
		"@fz_win_titlebutton_content": px(IconSize),
		"@fz_win_titlebutton_icon":    px(IconSize),
		"@fz_win_titlebutton_pad":     px((TitleButton - IconSize) / 2),
		"@fz_win_titlebutton_gap":     px(Space4),

		"@fz_win_radius_md": px(RadiusMD),
		"@fz_win_radius_lg": px(RadiusLG),

		"@fz_win_switch_w":      px(switchW),
		"@fz_win_switch_h":      px(switchH),
		"@fz_win_switch_radius": px(switchH / 2),
		"@fz_win_knob":          px(switchKnob),
		"@fz_win_knob_margin":   px(switchMargin),
		"@fz_win_knob_radius":   px(switchKnob / 2),

		"@fz_win_headline_tracking": strconv.FormatFloat(TypeHeadline.Tracking, 'f', -1, 64) + "px",
	}
	// The shared stylesheet tokens already carry some sizes and the strong weight; a window
	// token exists only where the stylesheet uses it.
	for _, s := range []struct {
		name         string
		spec         TypeSpec
		size, weight bool
	}{
		{"headline", TypeHeadline, true, true},
		{"display", TypeDisplay, true, true},
		{"body", TypeBody, false, true},
		{"title", TypeTitle, true, true},
		{"strong", TypeStrong, false, false},
		{"row_title", TypeRowTitle, true, true},
		{"description", TypeDescription, true, true},
		{"meta", TypeMeta, false, true},
		{"mono", TypeMono, false, true},
	} {
		if s.size {
			t["@fz_win_"+s.name+"_size"] = px(s.spec.Size)
		}
		if s.weight {
			t["@fz_win_"+s.name+"_weight"] = strconv.Itoa(s.spec.Weight)
		}
		t["@fz_win_"+s.name+"_lh"] = lineHeight(s.spec)
	}
	return t
}

// controlH is the height of buttons and entries in the window: the compact end of the
// 28-32 range.
const controlH = RowHCompact

// DisabledOpacity fades a disabled button as a whole. It is the clearly faded value that
// still keeps every button label at 4.5:1 on its own fill, composited over the panel, the
// base and a card in both appearances: at 0.5 the light secondary button falls to ~3.3:1.
const DisabledOpacity = 0.65

// TitleButton is the square a window control (close, minimize, maximize) fills in the
// sidebar's brand row: three of them and their gaps leave the name room in SidebarW.
const TitleButton = Space24

// rowPadY is half of what a row title, the tight gap and a description leave of RowHDescribed.
func rowPadY() int {
	return (RowHDescribed - (TypeRowTitle.Line + Space2 + TypeDescription.Line)) / 2
}

// lineHeight is the unitless line-height ratio for t, rounded to four places.
func lineHeight(t TypeSpec) string {
	return strconv.FormatFloat(math.Round(float64(t.Line)/float64(t.Size)*1e4)/1e4, 'f', -1, 64)
}

// substituteWindow resolves the @fz_win_* placeholders by exact name; unknown names are left
// so the consistency test can catch them.
func substituteWindow(src string) string {
	tokens := windowTokens()
	return windowTokenRe.ReplaceAllStringFunc(src, func(m string) string {
		if v, ok := tokens[m]; ok {
			return v
		}
		return m
	})
}
