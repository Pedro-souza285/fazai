package style

import (
	"regexp"
	"strings"
	"testing"
)

func TestHUDCSSIsDeterministic(t *testing.T) {
	// Compare two independent builds, not the cached string to itself.
	if a, b := buildHUDCSS(), buildHUDCSS(); a != b {
		t.Error("HUDCSS generation is not deterministic")
	}
}

var (
	defineRe = regexp.MustCompile(`^@define-color (fazai_[a-z_]+) (#[0-9a-f]{6});$`)
	refRe    = regexp.MustCompile(`@(fazai_[a-z_]+)`)
	phRe     = regexp.MustCompile(`@(fz_[a-z_]+)`)
)

// Every rule is scoped under .fazai-hud so the provider cannot leak into the window, and
// every @define-color stays in the fazai_ namespace. Selector lines may contain descendant
// and comma-separated selectors — they are all checked.
func TestHUDCSSIsScoped(t *testing.T) {
	defined := map[string]bool{}
	inComment := false
	var sel strings.Builder
	checkSels := func() {
		for _, s := range strings.Split(sel.String(), ",") {
			if s = strings.TrimSpace(s); s != "" && !strings.HasPrefix(s, ".fazai-hud") {
				t.Errorf("unscoped selector %q", s)
			}
		}
		sel.Reset()
	}
	for _, line := range strings.Split(HUDCSS(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Comments may hold arbitrary text, including braces.
		if inComment {
			if strings.Contains(line, "*/") {
				inComment = false
			}
			continue
		}
		if strings.HasPrefix(line, "/*") {
			if !strings.Contains(line, "*/") {
				inComment = true
			}
			continue
		}
		if m := defineRe.FindStringSubmatch(line); m != nil {
			defined[m[1]] = true
			continue
		}
		if strings.HasPrefix(line, "@") {
			t.Errorf("un-namespaced at-rule %q", line)
			continue
		}
		if i := strings.Index(line, "{"); i >= 0 {
			// The text before "{" (possibly one-line rules or the last part of a
			// comma-separated selector) completes the pending selector.
			sel.WriteString(" " + strings.TrimSpace(line[:i]))
			checkSels()
			continue
		}
		if strings.HasSuffix(line, ",") {
			// A selector that continues on the next line.
			sel.WriteString(" " + line)
			continue
		}
		// Everything else — "}" closers and declarations — carries no selector.
	}
	if len(defined) == 0 {
		t.Fatal("no fazai_ colors defined")
	}
	for _, m := range refRe.FindAllStringSubmatch(HUDCSS(), -1) {
		if !defined[m[1]] {
			t.Errorf("undefined color referenced: @%s", m[1])
		}
	}
}

func TestHUDCSSHasNoLeftoverPlaceholders(t *testing.T) {
	if m := phRe.FindString(HUDCSS()); m != "" {
		t.Errorf("unsubstituted placeholder in output: %s", m)
	}
}

// The defines must carry the token values, not copies.
func TestHUDCSSDefinesMatchTokens(t *testing.T) {
	css := HUDCSS()
	for name, want := range map[string]RGB{
		"fazai_plate":        HUDPlate,
		"fazai_text":         HUDLabel,
		"fazai_focus":        HUDFocus,
		"fazai_primary_fill": HUDPrimaryFill,
	} {
		if !strings.Contains(css, "@define-color "+name+" "+want.Hex()+";") {
			t.Errorf("%s does not carry token %s", name, want.Hex())
		}
	}
	for _, sc := range StateColors {
		for _, want := range []string{
			"@define-color fazai_dot_" + string(sc.State) + " " + sc.Color.Dot.Hex(),
			"@define-color fazai_text_" + string(sc.State) + " " + sc.Color.Text.Hex(),
			".fazai-hud." + StateClass(sc.State) + " .fazai-status-dot",
			".fazai-hud." + StateClass(sc.State) + " .fazai-state-label",
		} {
			if !strings.Contains(css, want) {
				t.Errorf("stylesheet is missing %q", want)
			}
		}
	}
	// The status dot rule specifically: diameter StatusDot, radius StatusDot/2.
	if !strings.Contains(css, "min-width: 8px;\n  min-height: 8px;\n  border-radius: 4px;") {
		t.Error("status dot rule does not carry StatusDot/StatusDot/2")
	}
	// Tokens the source file consumes through placeholders land with the right values.
	for _, want := range []string{
		"border-radius: 14px",
		"min-height: 28px",
		"min-width: 8px",
		"font-size: 13px",
		"font-weight: 530",
		`font-feature-settings: "tnum" 1`,
		"transition: none",
		"background-image: none",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet is missing %q", want)
		}
	}
}

// The HUD's dark look is baked into the values, not negotiated with the theme: no media
// queries, and every surface fill in the stylesheet is a dark token.
func TestHUDCSSStaysDark(t *testing.T) {
	css := HUDCSS()
	if strings.Contains(css, "prefers-color-scheme") || strings.Contains(css, "@media") {
		t.Error("HUD stylesheet must not branch on the theme")
	}
	for name, c := range map[string]RGB{
		"fazai_plate": HUDPlate, "fazai_row": HUDRow, "fazai_selected": HUDSelected,
		"fazai_button": HUDButton, "fazai_hairline": HUDHairline, "fazai_entry_fill": HUDEntryFill,
	} {
		if !strings.Contains(css, "@define-color "+name+" "+c.Hex()) {
			t.Errorf("surface %s is not the dark token %s", name, c.Hex())
		}
	}
}
