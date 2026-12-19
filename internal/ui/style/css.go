package style

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// fazai-hud.css is the authored stylesheet: rules stay readable as CSS while the numbers
// come from the Go tokens. @fz_* placeholders are substituted below; @fazai_* references
// are resolved by the generated @define-color prelude.
//
//go:embed fazai-hud.css
var hudCSSSource string

// HUDCSS returns the HUD stylesheet: the color defines generated from the tokens plus the
// embedded fazai-hud.css with every @fz_* placeholder resolved. Every rule in the source
// is scoped under .fazai-hud, so the provider can be application-wide.
func HUDCSS() string {
	hudCSSOnce.Do(func() { hudCSS = buildHUDCSS() })
	return hudCSS
}

var (
	hudCSSOnce sync.Once
	hudCSS     string
)

func buildHUDCSS() string {
	defines := hudDefines()
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(defines)) {
		fmt.Fprintf(&b, "@define-color %s %s;\n", name, defines[name].Hex())
	}
	b.WriteByte('\n')
	b.WriteString(substitute(hudCSSSource))
	return b.String()
}

// hudDefines maps every @fazai_* name the stylesheet may use to its color. Dot and text
// are separate names per state even where the values coincide: the roles are distinct.
func hudDefines() map[string]RGB {
	d := map[string]RGB{
		"fazai_plate":         HUDPlate,
		"fazai_row":           HUDRow,
		"fazai_selected":      HUDSelected,
		"fazai_button":        HUDButton,
		"fazai_hairline":      HUDHairline,
		"fazai_entry_fill":    HUDEntryFill,
		"fazai_text":          HUDLabel,
		"fazai_muted":         HUDMuted,
		"fazai_focus":         HUDFocus,
		"fazai_primary_fill":  HUDPrimaryFill,
		"fazai_primary_text":  HUDPrimaryText,
		"fazai_primary_hover": HUDPrimaryHover,
	}
	for _, sc := range StateColors {
		d["fazai_dot_"+string(sc.State)] = sc.Color.Dot
		d["fazai_text_"+string(sc.State)] = sc.Color.Text
	}
	return d
}

func px(v int) string { return strconv.Itoa(v) + "px" }

// substitute replaces the @fz_* placeholders in src with token values. Unknown placeholders
// are left so the consistency test can catch them.
func substitute(src string) string {
	for _, s := range []struct{ token, value string }{
		{"@fz_radius_capsule", px(RadiusCapsule)},
		{"@fz_radius_button", px(RadiusCapsuleButton)},
		{"@fz_dot_size", px(StatusDot)},
		{"@fz_dot_radius", px(StatusDot / 2)},
		{"@fz_button_h", px(CloseTarget)},
		{"@fz_entry_h", px(RowHCompact)},
		{"@fz_pad_x", px(Space12)},
		{"@fz_pad_y", px(Space8)},
		{"@fz_body_size", px(TypeBody.Size)},
		{"@fz_label_size", px(TypeStrong.Size)},
		{"@fz_label_weight", strconv.Itoa(TypeStrong.Weight)},
		{"@fz_meta_size", px(TypeMeta.Size)},
		{"@fz_mono_size", px(TypeMono.Size)},
	} {
		src = strings.ReplaceAll(src, s.token, s.value)
	}
	return src
}
