package win32

import "testing"

func TestParseKey(t *testing.T) {
	for tok, want := range map[string]uint16{
		"a": 'A', "Z": 'Z', "7": '7', "enter": vkReturn, " Ctrl ": vkLControl, "rshift": vkRShift,
		"cmd": vkLWin, "win": vkLWin, "super": vkLWin, "f1": vkF1, "f12": vkF1 + 11, "pagedown": vkNext,
		"esc": vkEscape, "del": vkDelete, "altright": vkRMenu, "space": vkSpace,
	} {
		if got, ok := parseKey(tok); !ok || got.vk != want || got.char != 0 {
			t.Errorf("parseKey(%q) = %+v, %v; want vk %#x", tok, got, ok, want)
		}
	}
	for _, c := range layoutPunct {
		if got, ok := parseKey(string(c)); !ok || got.char != c || got.vk != 0 {
			t.Errorf("parseKey(%q) = %+v, %v; want a layout character", c, got, ok)
		}
	}
	for _, tok := range []string{"", " ", "f13", "f0", "ab", "é", "hyper", "!", "?", "+", "ctrl+a", "\x00"} {
		if _, ok := parseKey(tok); ok {
			t.Errorf("parseKey(%q) accepted", tok)
		}
	}
}

func TestDecodeVkKeyScan(t *testing.T) {
	cases := []struct {
		in   int16
		want layoutKey
		ok   bool
	}{
		{0x00BF, layoutKey{vk: 0xBF}, true},
		{0x0137, layoutKey{vk: 0x37, shift: true}, true},
		{0x0638, layoutKey{vk: 0x38, ctrl: true, alt: true}, true},
		{-1, layoutKey{}, false},
		{0x08BF, layoutKey{}, false}, // Hankaku
		{0x10BF, layoutKey{}, false}, // reserved
		{0x00FF, layoutKey{}, false},
	}
	for _, c := range cases {
		got, ok := decodeVkKeyScan(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("decodeVkKeyScan(%#x) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

// A failed lookup must never become a key press of VK 0.
func TestRegressionDecodeVkKeyScanRejectsVK0(t *testing.T) {
	for _, r := range []int16{0x0000, 0x0100, 0x0600} {
		if got, ok := decodeVkKeyScan(r); ok {
			t.Errorf("decodeVkKeyScan(%#x) = %+v, accepted VK 0", r, got)
		}
	}
}

func TestExtendedVK(t *testing.T) {
	for _, vk := range []uint16{vkLeft, vkDelete, vkRMenu, vkRControl, vkLWin, vkPrior, vkInsert} {
		if !extendedVK(vk) {
			t.Errorf("%#x should be extended", vk)
		}
	}
	for _, vk := range []uint16{'A', vkReturn, vkLShift, vkLControl, vkLMenu, vkTab, vkF1} {
		if extendedVK(vk) {
			t.Errorf("%#x should not be extended", vk)
		}
	}
}
