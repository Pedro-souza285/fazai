package wayland

import (
	"strings"
	"testing"
)

// Keys sit on their real evdev codes (+8 for xkb): apps such as Chromium name the physical key
// from the code, and a space on any other code reaches web pages as some other key.
func TestBaseKeycodesAreRealKeys(t *testing.T) {
	for tok, want := range map[string]uint32{
		"shift": 42, "rshift": 54, "ctrl": 29, "alt": 56, "cmd": 125, "super": 125,
		"enter": 28, "tab": 15, "esc": 1, "backspace": 14, "delete": 111, "space": 57,
		"left": 105, "pagedown": 109, "f1": 59, "f10": 68, "f11": 87, "f12": 88,
		"a": 30, "q": 16, "z": 44, "m": 50, "1": 2, "0": 11, "/": 53, "-": 12,
		"A": 30, " Ctrl ": 29,
	} {
		if got, _, ok := baseKeycode(tok); !ok || got != want+evdevOffset {
			t.Errorf("baseKeycode(%q) = %d, %v; want evdev %d", tok, got, ok, want)
		}
	}
	for _, tok := range []string{"hyper", "!", "é"} {
		if _, _, ok := baseKeycode(tok); ok {
			t.Errorf("token %q must be rejected", tok)
		}
	}
	if _, mod, _ := baseKeycode("ctrl"); mod != modControl {
		t.Errorf("ctrl modifier mask %d", mod)
	}
}

func TestBaseRunesUseShiftLikeAUSKeyboard(t *testing.T) {
	for r, want := range map[rune]runeKey{
		'a': {30 + evdevOffset, false}, 'A': {30 + evdevOffset, true}, ' ': {57 + evdevOffset, false},
		'!': {2 + evdevOffset, true}, '"': {40 + evdevOffset, true}, '\'': {40 + evdevOffset, false},
		'~': {41 + evdevOffset, true}, '\n': {28 + evdevOffset, false}, '\r': {28 + evdevOffset, false},
	} {
		if got, ok := baseRuneKeycode(r); !ok || got != want {
			t.Errorf("baseRuneKeycode(%q) = %+v, %v; want %+v", r, got, ok, want)
		}
	}
	if _, ok := baseRuneKeycode('é'); ok {
		t.Error("é is not on a US keyboard")
	}
}

func TestTextKeycodesAvoidBaseKeys(t *testing.T) {
	base := map[uint32]bool{}
	for _, k := range xkbBaseKeys {
		if base[k.keycode()] {
			t.Errorf("keycode %d used twice in the base layout", k.keycode())
		}
		base[k.keycode()] = true
	}
	seen := map[uint32]bool{}
	for _, kc := range xkbTextKeycodes {
		if base[kc] || seen[kc] || kc < xkbFirstKeycode || kc > xkbLastKeycode {
			t.Errorf("text keycode %d collides or is out of range", kc)
		}
		seen[kc] = true
	}
	if seen[96+evdevOffset] {
		t.Error("keypad Enter reaches pages as keyCode 13 and must not carry text")
	}
}

func TestTextKeysyms(t *testing.T) {
	for r, want := range map[rune]string{'A': "U0041", 'é': "U00E9", '€': "U20AC", '\n': "Return", '\t': "Tab", '\x07': "", '\u200b': ""} {
		if got := textKeysymName(r); got != want {
			t.Errorf("textKeysymName(%U) = %q, want %q", r, got, want)
		}
	}
	if _, err := buildKeymaps("bell\x07"); err == nil {
		t.Error("control characters must be rejected")
	}
}

func TestBuildKeymapsSplitsAndReusesBaseKeys(t *testing.T) {
	maps, err := buildKeymaps("Hello, World! 123 \"ok\"\n")
	if err != nil || len(maps) != 1 || len(maps[0].chars) != 0 {
		t.Fatalf("US keyboard text should need only the base keymap: %d maps, %v", len(maps), err)
	}
	var b strings.Builder
	for r := rune(0x4e00); r < 0x4e00+400; r++ {
		b.WriteRune(r)
	}
	maps, err = buildKeymaps(b.String())
	if want := (400 + len(xkbTextKeycodes) - 1) / len(xkbTextKeycodes); err != nil || len(maps) != want {
		t.Fatalf("400 extra characters: %d keymaps, %v; want %d", len(maps), err, want)
	}
	text := map[uint32]bool{}
	for _, kc := range xkbTextKeycodes {
		text[kc] = true
	}
	for _, km := range maps {
		if !strings.Contains(km.text, "key <K50> { [ Shift_L ] };") || !strings.Contains(km.text, "modifier_map Control { <K37>, <K105> };") {
			t.Fatal("every keymap must carry the base layout")
		}
		for _, kc := range km.chars {
			if !text[kc] {
				t.Fatalf("text keycode %d is not one of xkbTextKeycodes", kc)
			}
		}
	}
}

func TestBaseKeysHaveShiftLevels(t *testing.T) {
	km := renderKeymap(nil).text
	for _, want := range []string{"[ Tab, ISO_Left_Tab ]", "[ a, A ]", "[ u, U ]", "[ 1, exclam ]", "[ apostrophe, quotedbl ]"} {
		if !strings.Contains(km, want) {
			t.Errorf("keymap lacks %q", want)
		}
	}
}
