package win32

import (
	"fmt"
	"strings"
)

// Virtual-key codes (winuser.h). The token vocabulary is the one the Wayland backend accepts
// (keymap.go), so a chord the model learned on Linux means the same key here.
const (
	vkBack     = 0x08
	vkTab      = 0x09
	vkReturn   = 0x0D
	vkCapital  = 0x14
	vkEscape   = 0x1B
	vkSpace    = 0x20
	vkPrior    = 0x21
	vkNext     = 0x22
	vkEnd      = 0x23
	vkHome     = 0x24
	vkLeft     = 0x25
	vkUp       = 0x26
	vkRight    = 0x27
	vkDown     = 0x28
	vkInsert   = 0x2D
	vkDelete   = 0x2E
	vkLWin     = 0x5B
	vkRWin     = 0x5C
	vkF1       = 0x70
	vkLShift   = 0xA0
	vkRShift   = 0xA1
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
)

var tokenVK = map[string]uint16{
	"backspace": vkBack, "tab": vkTab, "enter": vkReturn, "return": vkReturn,
	"shift": vkLShift, "lshift": vkLShift, "shiftleft": vkLShift, "rshift": vkRShift, "shiftright": vkRShift,
	"ctrl": vkLControl, "control": vkLControl, "lctrl": vkLControl, "controlleft": vkLControl,
	"rctrl": vkRControl, "controlright": vkRControl,
	"alt": vkLMenu, "option": vkLMenu, "lalt": vkLMenu, "altleft": vkLMenu, "ralt": vkRMenu, "altright": vkRMenu,
	"capslock": vkCapital, "escape": vkEscape, "esc": vkEscape, "space": vkSpace, "insert": vkInsert,
	"pageup": vkPrior, "pagedown": vkNext, "end": vkEnd, "home": vkHome,
	"left": vkLeft, "up": vkUp, "right": vkRight, "down": vkDown,
	"delete": vkDelete, "del": vkDelete,
	"cmd": vkLWin, "command": vkLWin, "meta": vkLWin, "super": vkLWin, "win": vkLWin,
	"lcmd": vkLWin, "metaleft": vkLWin, "rcmd": vkRWin, "metaright": vkRWin,
}

func init() {
	for i := 1; i <= 12; i++ {
		tokenVK[fmt.Sprintf("f%d", i)] = uint16(vkF1 + i - 1)
	}
}

// layoutPunct is the punctuation the Wayland backend takes as a key token: what a US keyboard
// types without Shift. On Windows the active layout decides which key (and which modifiers)
// produce the character, so "ctrl" + "/" is Ctrl+Shift+7 on a German layout, as its user would
// type it.
const layoutPunct = "`-=[]\\;',./"

// modifierVKs are the modifiers a chord may hold, released before typing text.
var modifierVKs = []uint16{vkLShift, vkRShift, vkLControl, vkRControl, vkLMenu, vkRMenu, vkLWin, vkRWin}

// keyToken is a parsed key token: a virtual key, or a character the active layout resolves.
type keyToken struct {
	vk   uint16
	char rune // non-zero: resolve through the keyboard layout
}

// parseKey maps a key token to a virtual key. Letters and digits map to themselves, which is what
// shortcuts mean on every layout: VK_A is the key the active layout calls A, and apps match
// Ctrl+A on it even on Cyrillic or Greek layouts.
func parseKey(token string) (keyToken, bool) {
	t := strings.ToLower(strings.TrimSpace(token))
	if vk, ok := tokenVK[t]; ok {
		return keyToken{vk: vk}, true
	}
	if len(t) != 1 {
		return keyToken{}, false
	}
	switch c := t[0]; {
	case c >= 'a' && c <= 'z':
		return keyToken{vk: uint16(c - 'a' + 'A')}, true
	case c >= '0' && c <= '9':
		return keyToken{vk: uint16(c)}, true
	case strings.IndexByte(layoutPunct, c) >= 0:
		return keyToken{char: rune(c)}, true
	}
	return keyToken{}, false
}

// layoutKey is what VkKeyScanExW reports for a character: the key and the modifiers it needs.
type layoutKey struct {
	vk               uint16
	shift, ctrl, alt bool
}

// decodeVkKeyScan splits VkKeyScanExW's result: virtual key in the low byte, shift state in the
// high byte (1 Shift, 2 Ctrl, 4 Alt). -1 in both bytes means the layout has no such key; Hankaku
// and the reserved bits (8, 16, 32) mean the character needs a state fazai cannot press. VK 0 is
// no key at all: a failed lookup never becomes a press.
func decodeVkKeyScan(r int16) (layoutKey, bool) {
	vk, state := uint8(r), uint8(uint16(r)>>8)
	if r == -1 || vk == 0 || vk == 0xFF || state&^0x07 != 0 {
		return layoutKey{}, false
	}
	return layoutKey{vk: uint16(vk), shift: state&1 != 0, ctrl: state&2 != 0, alt: state&4 != 0}, true
}

// extendedVK marks keys whose scan code needs KEYEVENTF_EXTENDEDKEY, or apps that read scan codes
// see the numeric keypad versions (arrows become 2/4/6/8).
func extendedVK(vk uint16) bool {
	switch vk {
	case vkPrior, vkNext, vkEnd, vkHome, vkLeft, vkUp, vkRight, vkDown, vkInsert, vkDelete,
		vkRControl, vkRMenu, vkLWin, vkRWin:
		return true
	}
	return false
}
