package style

import (
	"testing"

	"github.com/nathabonfim59/fazai/internal/core"
)

func TestHex(t *testing.T) {
	for _, tc := range []struct {
		c    RGB
		want string
	}{
		{RGB{0, 0, 0}, "#000000"},
		{RGB{255, 255, 255}, "#ffffff"},
		{RGB{0x0a, 0x2e, 0xad}, "#0a2ead"},
		{HUDLabel, "#ebebf0"},
	} {
		if got := tc.c.Hex(); got != tc.want {
			t.Errorf("%+v Hex = %q, want %q", tc.c, got, tc.want)
		}
	}
}

// The accent values are the design tokens, checked exactly — a drifted literal fails here
// before any capture run.
func TestStateColors(t *testing.T) {
	want := map[core.State]StateColor{
		core.StateListening:    {Glow: RGB{0xff, 0x06, 0x09}, Dot: RGB{0xff, 0x06, 0x09}, Text: RGB{0xff, 0x06, 0x09}},
		core.StateTranscribing: {Glow: RGB{0x0a, 0x2e, 0xad}, Dot: RGB{0x3b, 0x6c, 0xff}, Text: RGB{0x3b, 0x6c, 0xff}},
		core.StateThinking:     {Glow: RGB{0x0a, 0x2e, 0xad}, Dot: RGB{0x3b, 0x6c, 0xff}, Text: RGB{0x3b, 0x6c, 0xff}},
		core.StateActing:       {Glow: RGB{0x8b, 0x5c, 0xf6}, Dot: RGB{0x8b, 0x5c, 0xf6}, Text: RGB{0x8b, 0x5c, 0xf6}},
		core.StateWaiting:      {Glow: RGB{0xf5, 0xa5, 0x24}, Dot: RGB{0xf5, 0xa5, 0x24}, Text: RGB{0xf5, 0xa5, 0x24}},
		core.StatePaused:       {Glow: Dark.Muted, Dot: Dark.Muted, Text: Dark.Muted},
		core.StateDone:         {Glow: RGB{0x30, 0xd1, 0x58}, Dot: RGB{0x30, 0xd1, 0x58}, Text: RGB{0x30, 0xd1, 0x58}},
		core.StateError:        {Glow: RGB{0xff, 0x45, 0x3a}, Dot: RGB{0xff, 0x45, 0x3a}, Text: RGB{0xff, 0x45, 0x3a}},
	}
	if len(StateColors) != len(want) {
		t.Fatalf("StateColors has %d entries, want %d", len(StateColors), len(want))
	}
	seen := map[core.State]bool{}
	for _, sc := range StateColors {
		w, ok := want[sc.State]
		if !ok {
			t.Errorf("unexpected state %q", sc.State)
			continue
		}
		if sc.Color != w {
			t.Errorf("%s = %+v, want %+v", sc.State, sc.Color, w)
		}
		seen[sc.State] = true
	}
	for s := range want {
		if !seen[s] {
			t.Errorf("state %s missing from StateColors", s)
		}
	}
}

// The deep blue survives only as decoration; every mark a user must read uses the lift.
func TestBlueGlowPreservedWithReadableMarks(t *testing.T) {
	thinking, ok := Accent(core.StateThinking)
	if !ok {
		t.Fatal("no accent for thinking")
	}
	if thinking.Glow != (RGB{0x0a, 0x2e, 0xad}) {
		t.Errorf("thinking glow = %s, want the deep #0a2ead", thinking.Glow.Hex())
	}
	for _, role := range []RGB{thinking.Dot, thinking.Text} {
		if role != (RGB{0x3b, 0x6c, 0xff}) {
			t.Errorf("readable mark = %s, want the lifted #3b6cff", role.Hex())
		}
	}
	tr, _ := Accent(core.StateTranscribing)
	if tr != thinking {
		t.Error("transcribing and thinking must share the blue family")
	}
	if _, ok := Accent(core.StateIdle); ok {
		t.Error("idle must carry no accent")
	}
}

// The capsule stays dark whatever the theme: every HUD fill aliases a Dark field and is
// itself dark.
func TestHUDIsAlwaysDark(t *testing.T) {
	fills := map[string]RGB{
		"HUDPlate": HUDPlate, "HUDRow": HUDRow, "HUDSelected": HUDSelected,
		"HUDButton": HUDButton, "HUDHairline": HUDHairline, "HUDEntryFill": HUDEntryFill,
	}
	for name, f := range fills {
		if f.R > 0x40 || f.G > 0x40 || f.B > 0x40 {
			t.Errorf("%s = %s is not a dark fill", name, f.Hex())
		}
	}
	if HUDPlate != Dark.Base || HUDRow != Dark.Hover || HUDSelected != Dark.Selected ||
		HUDButton != Dark.Button || HUDHairline != Dark.Hairline || HUDEntryFill != Dark.Panel {
		t.Error("HUD fills must alias Dark palette tokens, not literals")
	}
	if HUDFocus != blueAccent.Dot {
		t.Error("the focus ring must reuse the readable blue mark")
	}
}

// Sweep the generated themes: corresponding surfaces must actually differ between Dark and
// Light, and no field may be the zero value.
func TestThemePalettesSweep(t *testing.T) {
	darkFields := []RGB{Dark.Base, Dark.Panel, Dark.Hover, Dark.Selected, Dark.Button, Dark.Hairline, Dark.Text, Dark.Muted}
	lightFields := []RGB{Light.Base, Light.Panel, Light.Hover, Light.Selected, Light.Button, Light.Hairline, Light.Text, Light.Muted}
	for i := range darkFields {
		if darkFields[i] == (RGB{}) || lightFields[i] == (RGB{}) {
			t.Errorf("palette field %d is the zero value", i)
		}
		if darkFields[i] == lightFields[i] {
			t.Errorf("palette field %d identical across themes: %s", i, darkFields[i].Hex())
		}
	}
}

func TestAccentLookupAndClasses(t *testing.T) {
	for _, sc := range StateColors {
		c, ok := Accent(sc.State)
		if !ok || c != sc.Color {
			t.Errorf("Accent(%s) = %+v, %v", sc.State, c, ok)
		}
		want := "fazai-" + string(sc.State)
		if got := StateClass(sc.State); got != want {
			t.Errorf("StateClass(%s) = %q, want %q", sc.State, got, want)
		}
	}
}
